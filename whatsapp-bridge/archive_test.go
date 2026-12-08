package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestResumes(t *testing.T) {
	at := time.Date(2026, 12, 8, 0, 30, 0, 0, time.UTC)
	e := archivedChat{At: at, Chats: []string{"5511999990003@s.whatsapp.net", "100000000000003@lid"}}

	if !resumes(e, at.Add(time.Minute), "morning, any room for tomorrow?") {
		t.Error("a message after the archive resumes the conversation")
	}
	if !resumes(e, at.Add(time.Minute), "") {
		t.Error("a photo or audio without caption also resumes it")
	}
	if resumes(e, at.Add(-time.Minute), "late message") {
		t.Error("a message older than the archive (delivered late) does not")
	}
	if resumes(e, at.Add(time.Minute), "[reaction 👍 to 3EB0ABC]") {
		t.Error("a reaction to the last message does not")
	}
	if resumes(e, at.Add(time.Minute), "[deleted message] 3EB0ABC") {
		t.Error("deleting a message does not")
	}
	if resumes(e, at.Add(time.Minute), "[sticker]") {
		t.Error("a sticker as a thank-you does not")
	}
}

func TestArchivedListRoundTrip(t *testing.T) {
	old, oldList := archFile, archList
	defer func() { archFile, archList = old, oldList }()
	archFile = filepath.Join(t.TempDir(), "archived_by_api.json")
	archList = nil

	e := archivedChat{At: time.Now().UTC().Truncate(time.Second), Note: "quote closed",
		Chats: []string{"5511999990003@s.whatsapp.net", "100000000000003@lid"}}
	for _, j := range e.Chats {
		archived()[j] = e
	}
	if err := saveArchived(); err != nil {
		t.Fatal(err)
	}

	archList = nil // read back from the file, as after a restart
	got := archived()
	if len(got) != 2 || got["100000000000003@lid"].Note != "quote closed" {
		t.Fatalf("both twins must come back from the file: %v", got)
	}
	if n := len(archivedEntries()); n != 1 {
		t.Errorf("one chat with its twin is one entry, got %d", n)
	}
}
