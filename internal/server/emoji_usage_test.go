package server

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	json "github.com/goccy/go-json"
)

func TestEmojiInFindsEmojiAndNotDigits(t *testing.T) {
	t.Parallel()
	for body, want := range map[string][]string{
		"":                    nil,
		"plain 123 #1 text":   nil,
		"ship it 🚀 and ✅":     {"🚀", "✅"},
		"👍🏽 then 👍":           {"👍🏽", "👍"},
		"keys 1️⃣ 2️⃣":        {"1️⃣", "2️⃣"},
		"5🎉 counts the party": {"🎉"},
		"family 👨‍👩‍👧 and flag 🇨🇿": {"👨‍👩‍👧", "🇨🇿"},
		"❤️ and ❤": {"❤️"},
	} {
		if got := emojiIn(body); !reflect.DeepEqual(got, want) {
			t.Errorf("emojiIn(%q) = %q, want %q", body, got, want)
		}
	}
	if got := emojiIn(strings.Repeat("🚀", 100)); len(got) != emojiPerMessage {
		t.Errorf("a wall of emoji counted %d, want %d", len(got), emojiPerMessage)
	}
}

type quickReactionsBody struct {
	Emoji    []string `json:"emoji"`
	Defaults []string `json:"defaults"`
}

func TestQuickReactionsDefaultSaveAndIsolation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	read := func(resp interface {
		Close() error
	}, decode func(any) error) quickReactionsBody {
		var out quickReactionsBody
		if err := decode(&out); err != nil {
			t.Fatal(err)
		}
		_ = resp.Close()
		return out
	}
	resp := f.request("GET", "/api/me/quick-reactions", nil, false)
	got := read(resp.Body, json.NewDecoder(resp.Body).Decode)
	if want := []string{"👍", "🆗", "✅"}; !reflect.DeepEqual(got.Emoji, want) || !reflect.DeepEqual(got.Defaults, want) {
		t.Fatalf("defaults: %+v", got)
	}
	resp = f.request("PUT", "/api/me/quick-reactions", map[string]any{"emoji": []string{"🚀", "🎉", "👍🏽"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if got = read(resp.Body, json.NewDecoder(resp.Body).Decode); !reflect.DeepEqual(got.Emoji, []string{"🚀", "🎉", "👍🏽"}) {
		t.Fatalf("saved: %+v", got)
	}
	resp = f.request("GET", "/api/me/quick-reactions", nil, false)
	if got = read(resp.Body, json.NewDecoder(resp.Body).Decode); !reflect.DeepEqual(got.Emoji, []string{"🚀", "🎉", "👍🏽"}) {
		t.Fatalf("reread: %+v", got)
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/quick-reactions", nil)
	if got = read(other.Body, json.NewDecoder(other.Body).Decode); !reflect.DeepEqual(got.Emoji, got.Defaults) {
		t.Fatalf("another user sees the choice: %+v", got)
	}
	for name, body := range map[string]map[string]any{
		"two emoji":   {"emoji": []string{"🚀", "🎉"}},
		"four emoji":  {"emoji": []string{"🚀", "🎉", "👍", "✅"}},
		"not emoji":   {"emoji": []string{"🚀", "x", "👍"}},
		"empty value": {"emoji": []string{"🚀", "", "👍"}},
		"a duplicate": {"emoji": []string{"🚀", "👍", "🚀"}},
	} {
		resp := f.request("PUT", "/api/me/quick-reactions", body, true)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("%s: %d", name, resp.StatusCode)
		}
	}
	resp = f.request("PUT", "/api/me/quick-reactions", map[string]any{"emoji": []string{"🚀", "🎉", "👍"}}, false)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("missing CSRF: %d", resp.StatusCode)
	}
}

func TestEmojiUsageCountsReactionsAndMessagesPerUser(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	cookie, csrf := registerSecondUser(t, f, "second")
	usage := func(own bool) []string {
		t.Helper()
		var resp = f.request("GET", "/api/me/emoji-usage", nil, false)
		if !own {
			resp = f.requestAs(t, cookie, csrf, "GET", "/api/me/emoji-usage", nil)
		}
		defer resp.Body.Close()
		var out struct {
			Emoji []string `json:"emoji"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 || out.Emoji == nil {
			t.Fatalf("usage: %d %v %+v", resp.StatusCode, err, out)
		}
		return out.Emoji
	}
	if got := usage(true); len(got) != 0 {
		t.Fatalf("a new person's usage is not empty: %v", got)
	}
	post := func(body string) string {
		resp := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]any{"body": body}, true)
		defer resp.Body.Close()
		var m struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || resp.StatusCode != 201 {
			t.Fatalf("post: %d %v", resp.StatusCode, err)
		}
		return m.ID
	}
	id := post("a plain message")
	if got := usage(true); len(got) != 0 {
		t.Fatalf("a message without emoji counted: %v", got)
	}
	post("🔥 and 🚀 and 🔥")
	post("🚀")
	post("🚀")
	react := func(method, emoji string) {
		resp := f.request(method, "/api/messages/"+id+"/reactions/"+url.PathEscape(emoji), nil, true)
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatalf("%s %s: %d", method, emoji, resp.StatusCode)
		}
	}
	react("PUT", "✅")
	react("PUT", "✅")    // already there: not a second use
	react("DELETE", "✅") // removing does not take the use back
	// 🚀 x3, 🔥 x2, ✅ x1
	if got, want := usage(true), []string{"🚀", "🔥", "✅"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %v, want %v", got, want)
	}
	if got := usage(false); len(got) != 0 {
		t.Fatalf("another user sees the usage: %v", got)
	}
}

func TestEmojiUsageIsCappedAtThirtySix(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// 0x1f600.. are 40 distinct emoji in the first block.
	for at := 0; at < 40; at++ {
		resp := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]any{"body": string(rune(0x1f600 + at))}, true)
		resp.Body.Close()
	}
	resp := f.request("GET", "/api/me/emoji-usage", nil, false)
	defer resp.Body.Close()
	var out struct {
		Emoji []string `json:"emoji"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Emoji) != 36 {
		t.Fatalf("usage: %v, %d emoji", err, len(out.Emoji))
	}
}
