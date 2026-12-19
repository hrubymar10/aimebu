package agenttools

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAttachmentPutStdioUploadsFromItsWorkspace(t *testing.T) {
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, "report.txt"), []byte("done"), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/rooms/room_one/attachments" || r.Header.Get("Authorization") != "Bearer aak_test" {
			t.Errorf("request: %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		body := make([]byte, 4)
		if _, err := file.Read(body); err != nil || string(body) != "done" {
			t.Errorf("file: %q %v", body, err)
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"att_uploaded"}`))
	}))
	defer server.Close()
	result := (Server{URL: server.URL, Key: "aak_test", Workdir: checkout}).call(t.Context(), "attachment_put", []byte(`{"room_id":"room_one","path":"report.txt"}`))
	if !strings.Contains(fmt.Sprint(result), "att_uploaded") {
		t.Fatalf("result=%v", result)
	}
}

func TestAttachmentPutInBothToolCatalogs(t *testing.T) {
	for _, answerTool := range []bool{false, true} {
		found := false
		for _, definition := range Definitions(answerTool, false) {
			if definition.Name == "attachment_put" {
				found = true
			}
		}
		if !found {
			t.Fatalf("answerTool=%v has no attachment_put", answerTool)
		}
	}
}

func TestReadAttachmentForPutConfinesPathsAndSize(t *testing.T) {
	checkout := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, "inside.txt"), []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "outside.txt"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "outside.txt"), filepath.Join(checkout, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inside.txt", filepath.Join(checkout, "inner-link.txt")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"inside.txt", filepath.Join(checkout, "inside.txt"), "inner-link.txt"} {
		data, _, err := ReadAttachmentForPut(checkout, checkout, path)
		if err != nil || string(data) != "inside" {
			t.Fatalf("read %q: %q, %v", path, data, err)
		}
	}
	for _, path := range []string{"../" + filepath.Base(outside) + "/outside.txt", filepath.Join(outside, "outside.txt"), "link.txt"} {
		if data, _, err := ReadAttachmentForPut(checkout, checkout, path); err == nil {
			t.Fatalf("escape %q read %q", path, data)
		}
	}
	big := filepath.Join(checkout, "big.bin")
	if err := os.WriteFile(big, bytes.Repeat([]byte("x"), MaxAttachmentBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadAttachmentForPut(checkout, checkout, big); err == nil || !strings.Contains(err.Error(), "10 MB") {
		t.Fatalf("over-limit result: %v", err)
	}
}
