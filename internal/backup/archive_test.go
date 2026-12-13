// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/storage"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, path, body string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(body), 0600))
}

func expectFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	if string(b) != want {
		t.Fatalf("%s: got %q", path, b)
	}
}

func TestRestoreConversation(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", "")
	ctx := t.Context()
	src, dst := t.TempDir(), t.TempDir()
	original := Store{DB: filepath.Join(src, "diana.db"), Version: "dev"}
	target := Store{DB: filepath.Join(dst, "new.db"), Version: "dev"}
	must(t, original.Init())
	must(t, target.Init())
	db, err := storage.NewSQLiteStore(original.DB)
	must(t, err)
	defer db.Close()
	must(t, db.SaveWebUIAuth(ctx, storage.WebUIAuth{Username: "demo", PasswordHash: "hash"}))
	must(t, db.SaveWebUISessions(ctx, storage.WebUISessionSet{Sessions: []storage.WebUISession{{TokenHash: "old"}}}))
	image := filepath.Join(src, "history-media", "objects", "图.png")
	file := filepath.Join(src, "history-media", "download-cache", "report.pdf")
	put(t, image, "picture")
	put(t, file, "document")
	put(t, filepath.Join(src, "workspace", "keep", "note.txt"), "note")
	put(t, filepath.Join(src, "config.yaml"), "not portable")
	put(t, filepath.Join(src, ".diana-updates", "backup"), "skip")
	event := assistant.MessageEvent{MessageID: "42", UserID: "13", Kind: "private", RawMessage: "正文 " + image, Segments: []assistant.MessageSegment{
		{Type: "image", Data: map[string]string{"cached_file": image}},
		{Type: "file", Data: map[string]string{"cached_file": file}},
		{Type: "record", Data: map[string]string{"file": "base64://dm9pY2U="}},
	}}
	_, _, err = db.EnqueueInboundEvent(ctx, "private:13", event)
	must(t, err)
	must(t, db.SaveLocalRoomMessages(ctx, "room", []assistant.LocalRoomMessage{{ID: "9", Text: image, Images: []string{image}}}))
	var buf bytes.Buffer
	summary, err := original.Export(ctx, &buf)
	must(t, err)
	if summary.Files != 4 || summary.Messages != 1 || summary.Media != 2 {
		t.Fatalf("summary %+v", summary)
	}
	must(t, os.RemoveAll(filepath.Join(src, "history-media")))
	put(t, target.DB, "before")
	put(t, target.DB+"-wal", "wal")
	put(t, filepath.Join(dst, "config.yaml"), "target")
	put(t, filepath.Join(dst, "history-media", "old"), "old picture")
	for _, bad := range [][]byte{buf.Bytes()[:buf.Len()-2], []byte("garbage")} {
		if _, err = target.Prepare(ctx, bytes.NewReader(bad)); err == nil {
			t.Fatal("accepted bad backup")
		}
		expectFile(t, target.DB, "before")
	}
	for _, cancel := range []bool{true, false} {
		p, err := target.Prepare(ctx, bytes.NewReader(buf.Bytes()))
		must(t, err)
		if p.Messages != 1 || p.Media != 2 {
			t.Fatal(p)
		}
		if err = target.Confirm("wrong"); err == nil {
			t.Fatal("wrong preview accepted")
		}
		must(t, target.Confirm(p.ID))
		expectFile(t, target.DB, "before")
		if cancel {
			must(t, target.Cancel())
			prev, err := target.Apply()
			must(t, err)
			if prev != "" {
				t.Fatal(prev)
			}
		}
	}
	prev, err := target.Apply()
	must(t, err)
	expectFile(t, filepath.Join(prev, "new.db"), "before")
	expectFile(t, filepath.Join(prev, "new.db-wal"), "wal")
	expectFile(t, filepath.Join(prev, "history-media", "old"), "old picture")
	expectFile(t, filepath.Join(dst, "config.yaml"), "target")
	expectFile(t, filepath.Join(dst, "workspace", "keep", "note.txt"), "note")
	restored, err := storage.NewSQLiteStore(target.DB)
	must(t, err)
	defer restored.Close()
	if _, ok, err := restored.LoadWebUISessions(ctx); ok || err != nil {
		t.Fatal("sessions survived", err)
	}
	room, err := restored.LoadLocalRoomMessages(ctx, "room")
	must(t, err)
	if len(room) != 1 || room[0].Text != image || len(room[0].Images) != 1 {
		t.Fatal(room)
	}
	expectFile(t, room[0].Images[0], "picture")
	msg, ok, err := restored.FindMessageEvent(ctx, "private:13", "42")
	must(t, err)
	if !ok || msg.RawMessage != event.RawMessage || len(msg.Segments) != 3 {
		t.Fatalf("%+v", msg)
	}
	expectFile(t, msg.Segments[0].Data["cached_file"], "picture")
	expectFile(t, msg.Segments[1].Data["cached_file"], "document")
	voice, ok, err := restored.LoadVoiceBlob(ctx, msg.Segments[2].Data["cached_blob_sha256"])
	if err != nil || !ok || string(voice) != "voice" {
		t.Fatalf("voice %q %v", voice, err)
	}
}

func TestUnpackRejectsUnexpectedEntries(t *testing.T) {
	for _, name := range []string{"history-media/../../out", "workspace/../bad", "/absolute", "config.yaml", "database.sqlite", "workspace/link", "workspace/bad\\path"} {
		t.Run(name, func(t *testing.T) {
			var b bytes.Buffer
			gz := gzip.NewWriter(&b)
			tw := tar.NewWriter(gz)
			must(t, tw.WriteHeader(&tar.Header{Name: database, ModTime: time.Now()}))
			hdr := &tar.Header{Name: name}
			if name == "workspace/link" {
				hdr.Typeflag = tar.TypeSymlink
				hdr.Linkname = "../bad"
			}
			must(t, tw.WriteHeader(hdr))
			must(t, tw.Close())
			must(t, gz.Close())
			dir := t.TempDir()
			if _, err := unpack(t.Context(), &b, dir); err == nil {
				t.Fatal("unexpected entry accepted")
			}
			entries, err := os.ReadDir(dir)
			must(t, err)
			if len(entries) != 1 || entries[0].Name() != database {
				t.Fatal(entries)
			}
		})
	}
}

func TestInterruptedSwitch(t *testing.T) {
	t.Setenv("DIANA_HISTORY_MEDIA_DIR", "")
	root := t.TempDir()
	s := Store{DB: filepath.Join(root, "diana.db")}
	stage := filepath.Join(s.Dir(), "pending")
	put(t, filepath.Join(stage, "preview.json"), `{"id":"preview"}`)
	put(t, filepath.Join(stage, "previous", "diana.db"), "old")
	put(t, filepath.Join(stage, "installing"), "")
	put(t, s.DB, "new")
	put(t, filepath.Join(stage, "data", "workspace", "keep", "note"), "incoming")
	prev, err := s.Apply()
	must(t, err)
	expectFile(t, filepath.Join(prev, "diana.db"), "old")
	expectFile(t, s.DB, "new")
	expectFile(t, filepath.Join(root, "workspace", "keep", "note"), "incoming")
	if prev, err = s.Apply(); err != nil || prev != "" {
		t.Fatal(prev, err)
	}
}
