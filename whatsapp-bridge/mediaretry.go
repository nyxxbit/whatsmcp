package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Media that reached this device through a history sync (after a re-pair, or a long time offline)
// usually answers 403/404/410: the CDN copy is gone or the stored path is stale. WhatsApp's own
// fix is a media retry receipt: the phone re-uploads the file and answers with a new direct path.
// It only works while the phone is online.

const mediaRetryTimeout = 60 * time.Second

var mediaRetryWaiters sync.Map // message ID -> chan *events.MediaRetry

// deliverMediaRetry hands the phone's answer to the download that is waiting for it.
func deliverMediaRetry(evt *events.MediaRetry) {
	if ch, ok := mediaRetryWaiters.Load(evt.MessageID); ok {
		select {
		case ch.(chan *events.MediaRetry) <- evt:
		default:
		}
	}
}

func isMediaGone(err error) bool {
	return errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410)
}

// senderJID rebuilds a group participant from the sender column, which stores only the user part.
// shortcut: guesses the server by length (LIDs are longer than phone numbers); store the full JID if it ever misfires.
func senderJID(user string) types.JID {
	if strings.Contains(user, "@") {
		if j, err := types.ParseJID(user); err == nil {
			return j
		}
	}
	if len(user) > 13 {
		return types.NewJID(user, types.HiddenUserServer)
	}
	return types.NewJID(user, types.DefaultUserServer)
}

// retryMediaDownload asks the phone to re-upload one message's media and downloads the new copy.
func retryMediaDownload(client *whatsmeow.Client, messageStore *MessageStore, messageID, chatJID string,
	mediaKey, fileSHA256, fileEncSHA256 []byte, mediaType whatsmeow.MediaType) ([]byte, error) {
	chat, err := types.ParseJID(chatJID)
	if err != nil {
		return nil, fmt.Errorf("bad chat jid %q: %w", chatJID, err)
	}
	var sender sql.NullString
	var fromMe bool
	if err := messageStore.db.QueryRow("SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?",
		messageID, chatJID).Scan(&sender, &fromMe); err != nil {
		return nil, fmt.Errorf("message not found: %w", err)
	}
	info := &types.MessageInfo{ID: messageID, MessageSource: types.MessageSource{
		Chat: chat, IsFromMe: fromMe, IsGroup: chat.Server == types.GroupServer}}
	if info.IsGroup && sender.Valid {
		info.Sender = senderJID(sender.String)
	}

	ch := make(chan *events.MediaRetry, 1)
	mediaRetryWaiters.Store(messageID, ch)
	defer mediaRetryWaiters.Delete(messageID)
	ctx, cancel := context.WithTimeout(context.Background(), mediaRetryTimeout)
	defer cancel()
	if err := client.SendMediaRetryReceipt(ctx, info, mediaKey); err != nil {
		return nil, fmt.Errorf("media retry receipt: %w", err)
	}
	select {
	case evt := <-ch:
		if evt.Error != nil {
			return nil, fmt.Errorf("phone answered the media retry with error %d", evt.Error.Code)
		}
		notif, err := whatsmeow.DecryptMediaRetryNotification(evt, mediaKey)
		if err != nil {
			return nil, fmt.Errorf("decrypt media retry: %w", err)
		}
		if notif.GetResult() != waMmsRetry.MediaRetryNotification_SUCCESS {
			return nil, fmt.Errorf("phone could not re-upload the media: %s", notif.GetResult())
		}
		path := notif.GetDirectPath()
		messageStore.db.Exec("UPDATE messages SET direct_path = ? WHERE id = ? AND chat_jid = ?", path, messageID, chatJID)
		return client.DownloadMediaWithPath(ctx, path, fileEncSHA256, fileSHA256, mediaKey, mediaType, "", false)
	case <-ctx.Done():
		return nil, fmt.Errorf("no media retry answer from the phone in %s (is it online?)", mediaRetryTimeout)
	}
}
