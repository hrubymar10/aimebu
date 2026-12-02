package agenttools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// UploadAttachmentBytes sends a bounded, already checked file to the agent upload route.
// The server repeats the size and content checks before staging it.
func UploadAttachmentBytes(ctx context.Context, serverURL, key, roomID, name string, data []byte, client *http.Client) ([]byte, error) {
	if len(data) == 0 || len(data) > MaxAttachmentBytes {
		return nil, errors.New("nonempty file up to 10 MB required")
	}
	var payload bytes.Buffer
	writer := multipart.NewWriter(&payload)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(serverURL, "/")+"/api/agent/rooms/"+url.PathEscape(roomID)+"/attachments", &payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated {
		return nil, errors.New(httpFailure(resp.StatusCode, answer))
	}
	if len(answer) > 1<<20 {
		return nil, errors.New("upload response exceeds 1 MB")
	}
	return answer, nil
}

func (s Server) putFromFile(ctx context.Context, roomID, path string) any {
	data, name, err := ReadAttachmentForPut(s.Workdir, s.Workdir, path)
	if err != nil {
		return toolResult(err.Error(), true)
	}
	answer, err := UploadAttachmentBytes(ctx, s.URL, s.Key, roomID, name, data, s.Client)
	if err != nil {
		return toolResult(err.Error(), true)
	}
	return toolResult(string(answer), false)
}

// ReadAttachmentForPut reads a regular file through an OS root. OpenRoot confines
// symlink traversal to the checkout, including when a link changes during open.
// cwd is the base for relative paths in the same filesystem view as path.
func ReadAttachmentForPut(checkout, cwd, path string) ([]byte, string, error) {
	if checkout == "" || path == "" {
		return nil, "", errors.New("checkout and path are required")
	}
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return nil, "", err
	}
	if cwd == "" {
		cwd = root
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	if !filepath.IsAbs(path) {
		return nil, "", errors.New("path must resolve to an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, "", errors.New("path is outside the agent's checkout")
	}
	anchor, err := os.OpenRoot(root)
	if err != nil {
		return nil, "", err
	}
	defer anchor.Close()
	f, err := anchor.Open(rel)
	if err != nil {
		return nil, "", fmt.Errorf("open file inside checkout: %w", err)
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !stat.Mode().IsRegular() {
		return nil, "", errors.New("path must name a regular file")
	}
	if stat.Size() == 0 || stat.Size() > MaxAttachmentBytes {
		return nil, "", errors.New("nonempty file up to 10 MB required")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxAttachmentBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 || len(data) > MaxAttachmentBytes {
		return nil, "", errors.New("nonempty file up to 10 MB required")
	}
	return data, filepath.Base(path), nil
}
