package watest

import (
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/gcmutil"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	"google.golang.org/protobuf/proto"
)

// MediaRetryEvent builds the event that the phone sends as the answer to a
// media retry request, encrypted like the real one.
func MediaRetryEvent(messageID string, chat types.JID, mediaKey []byte, result waMmsRetry.MediaRetryNotification_ResultType, directPath string) *events.MediaRetry {
	notif := &waMmsRetry.MediaRetryNotification{
		StanzaID: proto.String(messageID), DirectPath: proto.String(directPath), Result: result.Enum(),
	}
	plain, err := proto.Marshal(notif)
	if err != nil {
		panic(err)
	}
	key := hkdfutil.SHA256(mediaKey, nil, []byte("WhatsApp Media Retry Notification"), 32)
	iv := []byte("123456789012")
	ciphertext, err := gcmutil.Encrypt(key, iv, plain, []byte(messageID))
	if err != nil {
		panic(err)
	}
	return &events.MediaRetry{Ciphertext: ciphertext, IV: iv, MessageID: messageID, ChatID: chat}
}

// MediaRetryErrorEvent builds an unencrypted answer with an error code.
// Code 2 means that the phone does not have the file.
func MediaRetryErrorEvent(messageID string, chat types.JID, code int) *events.MediaRetry {
	return &events.MediaRetry{Error: &events.MediaRetryError{Code: code}, MessageID: messageID, ChatID: chat}
}
