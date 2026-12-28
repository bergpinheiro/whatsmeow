package whatsmeow

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"go.mau.fi/libsignal/ecc"
	"go.mau.fi/libsignal/keys/identity"
	"go.mau.fi/libsignal/keys/prekey"
	"go.mau.fi/libsignal/protocol"
	"go.mau.fi/libsignal/session"
	"go.mau.fi/libsignal/util/optional"
	"google.golang.org/protobuf/proto"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/keys"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// memorySessions keeps the Signal sessions of a test device.
type memorySessions struct {
	*store.NoopStore
	data map[string][]byte
}

func (m *memorySessions) GetSession(_ context.Context, address string) ([]byte, error) {
	return m.data[address], nil
}

func (m *memorySessions) HasSession(_ context.Context, address string) (bool, error) {
	return m.data[address] != nil, nil
}

func (m *memorySessions) GetManySessions(_ context.Context, addresses []string) (map[string][]byte, error) {
	sessions := make(map[string][]byte, len(addresses))
	for _, address := range addresses {
		sessions[address] = m.data[address]
	}
	return sessions, nil
}

func (m *memorySessions) PutSession(_ context.Context, address string, session []byte) error {
	m.data[address] = session
	return nil
}

func (m *memorySessions) PutManySessions(_ context.Context, sessions map[string][]byte) error {
	for address, session := range sessions {
		m.data[address] = session
	}
	return nil
}

func (m *memorySessions) IsTrustedIdentity(_ context.Context, _ string, _ [32]byte) (bool, error) {
	return true, nil
}

func newTestDevice(jid types.JID) *store.Device {
	noop := &store.NoopStore{}
	sessions := &memorySessions{NoopStore: noop, data: make(map[string][]byte)}
	identityKey := keys.NewKeyPair()
	return &store.Device{
		Log:            waLog.Noop,
		IdentityKey:    identityKey,
		SignedPreKey:   identityKey.CreateSignedPreKey(1),
		RegistrationID: 1,
		ID:             &jid,
		LID:            jid,
		Identities:     sessions,
		Sessions:       sessions,
		PreKeys:        noop,
		LIDs:           noop,
	}
}

func startSession(t *testing.T, from, to *store.Device) {
	t.Helper()
	bundle := prekey.NewBundle(
		to.RegistrationID, uint32(to.LID.Device), optional.NewEmptyUint32(), to.SignedPreKey.KeyID,
		nil, ecc.NewDjbECPublicKey(*to.SignedPreKey.Pub), *to.SignedPreKey.Signature,
		identity.NewKey(ecc.NewDjbECPublicKey(*to.IdentityKey.Pub)),
	)
	builder := session.NewBuilderFromSignal(from, to.LID.SignalAddress(), pbSerializer)
	if err := builder.ProcessBundle(context.Background(), bundle); err != nil {
		t.Fatalf("failed to start session with %s: %v", to.LID, err)
	}
}

func openNode(t *testing.T, node waBinary.Node, from, to *store.Device) *waE2E.Message {
	t.Helper()
	enc := node.GetChildByTag("enc")
	encrypted, err := protocol.NewPreKeySignalMessageFromBytes(enc.Content.([]byte), pbSerializer.PreKeySignalMessage, pbSerializer.SignalMessage)
	if err != nil {
		t.Fatalf("failed to parse message for %s: %v", to.LID, err)
	}
	builder := session.NewBuilderFromSignal(to, from.LID.SignalAddress(), pbSerializer)
	padded, err := session.NewCipher(builder, from.LID.SignalAddress()).DecryptMessage(context.Background(), encrypted)
	if err != nil {
		t.Fatalf("failed to decrypt message for %s: %v", to.LID, err)
	}
	plaintext, err := unpadMessage(padded, 2)
	if err != nil {
		t.Fatal(err)
	}
	var message waE2E.Message
	if err = proto.Unmarshal(plaintext, &message); err != nil {
		t.Fatal(err)
	}
	return &message
}

func sendToDevices(t *testing.T, to types.JID, dm bool, hook func(*waE2E.Message) *waE2E.Message) map[string]string {
	t.Helper()
	me := types.NewJID("100", types.HiddenUserServer)
	device := func(jid types.JID, id uint16) *store.Device {
		jid.Device = id
		return newTestDevice(jid)
	}
	sender := device(me, 7)
	receivers := []*store.Device{device(to, 0), device(to, 12), device(to, 99), device(me, 0), device(me, 3)}
	devices := make([]types.JID, len(receivers))
	for i, receiver := range receivers {
		startSession(t, sender, receiver)
		devices[i] = receiver.LID
	}

	cli := NewClient(sender, waLog.Noop)
	cli.MessageForPhones = hook
	message := &waE2E.Message{Conversation: proto.String("linked")}
	plaintext, dsmPlaintext, err := marshalMessage(to, message)
	if err != nil {
		t.Fatal(err)
	}
	if !dm {
		dsmPlaintext = nil
	}
	nodes, includeIdentity, err := cli.encryptMessageForAllDevices(
		context.Background(), to, message, devices, "ID", plaintext, dsmPlaintext, waBinary.Attrs{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !includeIdentity {
		t.Error("the device identity is missing for new sessions")
	}
	if len(nodes) != len(receivers) {
		t.Fatalf("got %d nodes, want %d", len(nodes), len(receivers))
	}
	got := make(map[string]string, len(nodes))
	for _, receiver := range receivers {
		for _, node := range nodes {
			if node.Attrs["jid"] != receiver.LID {
				continue
			}
			opened := openNode(t, node, sender, receiver)
			text := opened.GetConversation()
			if sent := opened.GetDeviceSentMessage(); sent != nil {
				text = "sent:" + sent.GetMessage().GetConversation()
			}
			got[receiver.LID.String()] = text
		}
	}
	return got
}

func assertContents(t *testing.T, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for jid, text := range want {
		if got[jid] != text {
			t.Errorf("%s got %q, want %q", jid, got[jid], text)
		}
	}
}

func phoneContent(_ *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String("phone")}
}

func TestEncryptMessageForAllDevices(t *testing.T) {
	to := types.NewJID("200", types.HiddenUserServer)
	same := map[string]string{
		"200@lid": "linked", "200:12@lid": "linked", "200:99@lid": "linked",
		"100@lid": "sent:linked", "100:3@lid": "sent:linked",
	}

	t.Run("phones get their own content", func(t *testing.T) {
		assertContents(t, sendToDevices(t, to, true, phoneContent), map[string]string{
			"200@lid": "phone", "200:12@lid": "linked", "200:99@lid": "linked",
			"100@lid": "sent:phone", "100:3@lid": "sent:linked",
		})
	})
	t.Run("without the hook", func(t *testing.T) {
		assertContents(t, sendToDevices(t, to, true, nil), same)
	})
	t.Run("the hook keeps the message", func(t *testing.T) {
		keep := func(_ *waE2E.Message) *waE2E.Message { return nil }
		assertContents(t, sendToDevices(t, to, true, keep), same)
	})
	t.Run("groups have one content", func(t *testing.T) {
		assertContents(t, sendToDevices(t, to, false, phoneContent), map[string]string{
			"200@lid": "linked", "200:12@lid": "linked", "200:99@lid": "linked",
			"100@lid": "linked", "100:3@lid": "linked",
		})
	})
}

func TestMessageForPhonesKeepsDeviceSentWrapper(t *testing.T) {
	cli := &Client{MessageForPhones: phoneContent}
	msg := &waE2E.Message{
		DeviceSentMessage: &waE2E.DeviceSentMessage{
			DestinationJID: proto.String("200@lid"),
			Message:        &waE2E.Message{Conversation: proto.String("linked")},
		},
		MessageContextInfo: &waE2E.MessageContextInfo{MessageSecret: []byte{1}},
	}

	got := cli.messageForPhones(msg)

	if got.GetDeviceSentMessage().GetMessage().GetConversation() != "phone" ||
		got.GetDeviceSentMessage().GetDestinationJID() != "200@lid" ||
		len(got.GetMessageContextInfo().GetMessageSecret()) != 1 {
		t.Errorf("unexpected message: %v", got)
	}
	if msg.GetDeviceSentMessage().GetMessage().GetConversation() != "linked" {
		t.Error("the original message was changed")
	}
}

func TestRetryReceiptResendsTheContentOfTheDevice(t *testing.T) {
	contact := types.NewJID("200", types.HiddenUserServer)
	group := types.NewJID("300", types.GroupServer)
	device := func(id uint16) types.JID {
		jid := contact
		jid.Device = id
		return jid
	}
	cases := map[string]struct {
		source types.MessageSource
		want   string
	}{
		"phone":           {types.MessageSource{Chat: contact, Sender: device(0)}, "phone"},
		"linked device":   {types.MessageSource{Chat: contact, Sender: device(12)}, "linked"},
		"hosted device":   {types.MessageSource{Chat: contact, Sender: device(99)}, "linked"},
		"phone in groups": {types.MessageSource{Chat: group, Sender: device(0), IsGroup: true}, "linked"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			cli := NewClient(newTestDevice(types.NewJID("100", types.HiddenUserServer)), waLog.Noop)
			asked := false
			cli.MessageForPhones = func(msg *waE2E.Message) *waE2E.Message {
				asked = true
				return phoneContent(msg)
			}
			receipt := &events.Receipt{MessageSource: test.source}
			message := &waE2E.Message{Conversation: proto.String("linked")}

			if got := cli.messageForRetryReceipt(receipt, message).GetConversation(); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}

			if test.source.IsGroup {
				// The handler needs sender keys for groups, the test store has none.
				return
			}

			// The whole handler: it only fails when sending, as the client is not connected.
			asked = false
			startSession(t, cli.Store, newTestDevice(test.source.Sender))
			if err := cli.addRecentMessage(context.Background(), test.source.Chat, "ID", message, nil); err != nil {
				t.Fatal(err)
			}
			node := &waBinary.Node{
				Tag:   "receipt",
				Attrs: waBinary.Attrs{"from": test.source.Sender},
				Content: []waBinary.Node{{
					Tag:   "retry",
					Attrs: waBinary.Attrs{"id": "ID", "t": strconv.FormatInt(time.Now().Unix(), 10), "count": "1"},
				}},
			}
			err := cli.handleRetryReceipt(context.Background(), receipt, node)
			if !errors.Is(err, ErrNotConnected) {
				t.Fatalf("got error %v, want %v", err, ErrNotConnected)
			}
			if asked != (test.want == "phone") {
				t.Errorf("phone content asked: %v", asked)
			}
		})
	}
}
