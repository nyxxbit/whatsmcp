package main

// Archive chats through app state, as the phone's own "Archive chat" does, without sending anything.
//
//	POST /api/archive {"chat_jid": "...", "note": "why"}      archive (chat_jids takes a list)
//	POST /api/archive {"chat_jid": "...", "archive": false}   unarchive
//	GET  /api/archive                                          what this API archived and is still archived
//
// A 1:1 chat goes together with its number/@lid twin, as in mute.go. A chat archived here comes back
// by itself when the conversation resumes: the first message after the archive, received or sent,
// unarchives it, whatever the phone's "Keep chats archived" says (reactions, stickers and deletions
// do not count). Chats archived on the phone are left alone. The list is store/archived_by_api.json.
//
// Gabriel, 08/12/2026: work chats get archived once their subject is closed, to keep the phone tidy.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

type archivedChat struct {
	At    time.Time `json:"at"`
	Note  string    `json:"note,omitempty"`
	Chats []string  `json:"chats"` // the chat and its twin, archived in the same patch
}

var (
	archMu   sync.Mutex
	archList map[string]archivedChat // each JID of each entry -> the entry; nil until read
	archFile = filepath.Join("store", "archived_by_api.json")
)

// archived returns the list, reading the file the first time. The caller holds archMu.
func archived() map[string]archivedChat {
	if archList == nil {
		archList = map[string]archivedChat{}
		if b, err := os.ReadFile(archFile); err == nil {
			var entries []archivedChat
			if err := json.Unmarshal(b, &entries); err != nil {
				fmt.Printf("[bridge] %s unreadable, starting empty: %v\n", archFile, err)
			}
			for _, e := range entries {
				for _, j := range e.Chats {
					archList[j] = e
				}
			}
		}
	}
	return archList
}

// archivedEntries is the list once per entry, oldest first. The caller holds archMu.
func archivedEntries() []archivedChat {
	out := []archivedChat{}
	seen := map[string]bool{}
	for _, e := range archived() {
		if len(e.Chats) > 0 && !seen[e.Chats[0]] {
			seen[e.Chats[0]] = true
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].At.Before(out[k].At) })
	return out
}

// saveArchived writes the list through a temporary file. The caller holds archMu.
func saveArchived() error {
	b, err := json.MarshalIndent(archivedEntries(), "", "  ")
	if err != nil {
		return err
	}
	tmp := archFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, archFile)
}

// resumes says whether a message stored now, in a chat this API archived, means the conversation came back.
func resumes(e archivedChat, ts time.Time, content string) bool {
	for _, p := range []string{"[reaction ", "[deleted message]", "[sticker]"} {
		if strings.HasPrefix(content, p) {
			return false
		}
	}
	return ts.After(e.At)
}

// lastMessage is the newest stored message of a chat, for the archive's message range (zero if none).
func lastMessage(chat types.JID) (time.Time, *waCommon.MessageKey) {
	if globalStore == nil {
		return time.Time{}, nil
	}
	var id string
	var fromMe bool
	var ts time.Time
	err := globalStore.db.QueryRow(`SELECT id, is_from_me, timestamp FROM messages WHERE chat_jid = ?
		AND COALESCE(content, '') NOT LIKE '[reaction %' ORDER BY timestamp DESC LIMIT 1`, chat.String()).Scan(&id, &fromMe, &ts)
	if err != nil {
		return time.Time{}, nil
	}
	if chat.Server == types.GroupServer && !fromMe {
		return ts, nil // the key would need the sender's full JID, and the store keeps only the user part
	}
	return ts, &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(fromMe), ID: proto.String(id)}
}

func archiveChats(ctx context.Context, c *whatsmeow.Client, jids []types.JID, archive bool) error {
	var patch appstate.PatchInfo
	for _, j := range jids {
		ts, key := lastMessage(j)
		p := appstate.BuildArchive(j, archive, ts, key)
		patch.Type = p.Type
		patch.Mutations = append(patch.Mutations, p.Mutations...)
	}
	return c.SendAppState(ctx, patch)
}

// unarchiveIfResumed runs after a live message, received or sent, is stored.
func unarchiveIfResumed(c *whatsmeow.Client, chatJID string, ts time.Time, content string) {
	archMu.Lock()
	e, ok := archived()[chatJID]
	if !ok || !resumes(e, ts, content) {
		archMu.Unlock()
		return
	}
	for _, j := range e.Chats {
		delete(archList, j)
	}
	if err := saveArchived(); err != nil {
		fmt.Printf("[bridge] archive list not saved: %v\n", err)
	}
	archMu.Unlock()

	go func() {
		var jids []types.JID
		for _, s := range e.Chats {
			if j, err := types.ParseJID(s); err == nil {
				jids = append(jids, j)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := archiveChats(ctx, c, jids, false); err != nil {
			fmt.Printf("[bridge] %s resumed, but unarchiving failed (kept on the list, the next message retries): %v\n", chatJID, err)
			archMu.Lock()
			for _, j := range e.Chats {
				archived()[j] = e
			}
			saveArchived()
			archMu.Unlock()
			return
		}
		fmt.Printf("[bridge] conversation resumed, unarchived %v\n", e.Chats)
	}()
}

func init() {
	http.HandleFunc("/api/archive", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			archMu.Lock()
			entries := archivedEntries()
			archMu.Unlock()
			json.NewEncoder(w).Encode(entries)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		c := globalClient
		if c == nil || c.Store.ID == nil {
			http.Error(w, "not connected", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			ChatJID  string   `json:"chat_jid"`
			ChatJIDs []string `json:"chat_jids"`
			Archive  *bool    `json:"archive"`
			Note     string   `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		targets := req.ChatJIDs
		if req.ChatJID != "" {
			targets = append(targets, req.ChatJID)
		}
		if len(targets) == 0 {
			http.Error(w, "chat_jid or chat_jids is required", http.StatusBadRequest)
			return
		}
		archive := req.Archive == nil || *req.Archive

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		var groups [][]string // one per target: the chat and its twin
		var jids []types.JID
		seen := map[types.JID]bool{}
		for _, s := range targets {
			j, err := types.ParseJID(s)
			if err != nil || j.User == "" {
				http.Error(w, fmt.Sprintf("invalid chat_jid %q", s), http.StatusBadRequest)
				return
			}
			chats := []types.JID{j}
			if isPersonChat(j) {
				chats = chatTwins(ctx, c, j)
			}
			var g []string
			for _, x := range chats {
				if !seen[x] {
					seen[x] = true
					jids = append(jids, x)
					g = append(g, x.String())
				}
			}
			if len(g) > 0 {
				groups = append(groups, g)
			}
		}
		if err := archiveChats(ctx, c, jids, archive); err != nil {
			fmt.Printf("Archive=%v failed for %v: %v\n", archive, jids, err)
			json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": err.Error()})
			return
		}

		archMu.Lock()
		list := archived()
		now := time.Now()
		var names []string
		for _, g := range groups {
			names = append(names, g...)
			if archive {
				e := archivedChat{At: now, Note: req.Note, Chats: g}
				for _, j := range g {
					list[j] = e
				}
				continue
			}
			for _, j := range g {
				if e, ok := list[j]; ok {
					for _, x := range e.Chats {
						delete(list, x)
					}
				}
			}
		}
		serr := saveArchived()
		archMu.Unlock()

		fmt.Printf("Archive=%v %v (%s)\n", archive, names, req.Note)
		resp := map[string]interface{}{"success": true, "archived": archive, "chats": names}
		if serr != nil {
			resp["warning"] = "archived on WhatsApp, but the list was not saved: " + serr.Error()
		}
		json.NewEncoder(w).Encode(resp)
	})
}
