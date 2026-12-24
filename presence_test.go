package whatsmeow

import (
	"context"
	"errors"
	"testing"

	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

type fakeLIDStore struct {
	*store.NoopStore
	lid   types.JID
	err   error
	calls int
}

func (f *fakeLIDStore) GetLIDForPN(_ context.Context, _ types.JID) (types.JID, error) {
	f.calls++
	return f.lid, f.err
}

func TestResolveChatPresenceTarget(t *testing.T) {
	pn := types.NewJID("5511999999999", types.DefaultUserServer)
	lid := types.NewJID("111111111111111", types.HiddenUserServer)
	group := types.NewJID("120363000000000000", types.GroupServer)
	tests := []struct {
		name  string
		lids  fakeLIDStore
		input types.JID
		want  types.JID
		calls int
	}{
		{"known LID", fakeLIDStore{lid: lid}, pn, lid, 1},
		{"already a LID", fakeLIDStore{lid: lid}, lid, lid, 0},
		{"group", fakeLIDStore{lid: lid}, group, group, 0},
		{"store error", fakeLIDStore{err: errors.New("closed")}, pn, pn, 1},
		{"unknown LID while disconnected", fakeLIDStore{}, pn, pn, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lids := tt.lids
			lids.NoopStore = &store.NoopStore{}
			cli := NewClient(&store.Device{LIDs: &lids}, waLog.Noop)
			if got := cli.resolveChatPresenceTarget(context.Background(), tt.input); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
			if lids.calls != tt.calls {
				t.Errorf("got %d lookups, want %d", lids.calls, tt.calls)
			}
		})
	}
}

func TestSendChatPresenceBeforePairing(t *testing.T) {
	cli := NewClient(&store.Device{}, waLog.Noop)
	pn := types.NewJID("5511999999999", types.DefaultUserServer)
	err := cli.SendChatPresence(context.Background(), pn, types.ChatPresenceComposing, types.ChatPresenceMediaText)
	if !errors.Is(err, ErrNotConnected) {
		t.Errorf("got %v, want %v", err, ErrNotConnected)
	}
}
