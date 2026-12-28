package whatsmeow

import (
	"context"
	"fmt"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// messageForPhones returns the content MessageForPhones picks for the main devices, nil when they get msg itself.
// A message to our own devices comes wrapped in DeviceSentMessage and keeps the wrapper.
func (cli *Client) messageForPhones(msg *waE2E.Message) *waE2E.Message {
	if cli.MessageForPhones == nil || msg == nil {
		return nil
	}
	sent := msg.GetDeviceSentMessage()
	if sent == nil {
		return cli.MessageForPhones(msg)
	}
	inner := cli.MessageForPhones(sent.GetMessage())
	if inner == nil {
		return nil
	}
	return &waE2E.Message{
		DeviceSentMessage: &waE2E.DeviceSentMessage{
			DestinationJID: sent.DestinationJID,
			Message:        inner,
			Phash:          sent.Phash,
		},
		MessageContextInfo: msg.MessageContextInfo,
	}
}

// messageForRetryReceipt returns the content to resend to the device that asked for a retry: the same it was sent first.
func (cli *Client) messageForRetryReceipt(receipt *events.Receipt, msg *waE2E.Message) *waE2E.Message {
	if receipt.IsGroup || receipt.Sender.Device != 0 {
		return msg
	}
	if phoneMessage := cli.messageForPhones(msg); phoneMessage != nil {
		return phoneMessage
	}
	return msg
}

// encryptMessageForAllDevices encrypts the message of a chat for its devices. In DMs the main devices get their own
// content when MessageForPhones asks for it. Groups have no dsmPlaintext and one content for everyone.
func (cli *Client) encryptMessageForAllDevices(
	ctx context.Context,
	to types.JID,
	message *waE2E.Message,
	allDevices []types.JID,
	id types.MessageID,
	plaintext, dsmPlaintext []byte,
	encAttrs waBinary.Attrs,
) ([]waBinary.Node, bool, error) {
	var phoneMessage *waE2E.Message
	if dsmPlaintext != nil && to != types.MuseJID {
		phoneMessage = cli.messageForPhones(message)
	}
	if phoneMessage == nil {
		return cli.encryptMessageForDevices(ctx, allDevices, id, plaintext, dsmPlaintext, encAttrs)
	}

	phonePlaintext, phoneDSMPlaintext, err := marshalMessage(to, phoneMessage)
	if err != nil {
		return nil, false, fmt.Errorf("failed to marshal message for phones: %w", err)
	}
	var phones, linked []types.JID
	for _, jid := range allDevices {
		if jid.Device == 0 {
			phones = append(phones, jid)
		} else {
			linked = append(linked, jid)
		}
	}
	nodes, includeIdentity, err := cli.encryptMessageForDevices(ctx, phones, id, phonePlaintext, phoneDSMPlaintext, encAttrs)
	if err != nil {
		return nil, false, err
	}
	linkedNodes, linkedIdentity, err := cli.encryptMessageForDevices(ctx, linked, id, plaintext, dsmPlaintext, encAttrs)
	if err != nil {
		return nil, false, err
	}
	return append(nodes, linkedNodes...), includeIdentity || linkedIdentity, nil
}
