package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

type wire func(*http.Request) string

func (f wire) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(f(r)))}, nil
}
func check(t *testing.T, b bool) {
	t.Helper()
	if !b {
		t.Fatal("assertion failed")
	}
}
func TestChat(t *testing.T) {
	dir := t.TempDir() + "/private"
	a := open(dir)
	var payload string
	mock := wire(func(r *http.Request) string {
		b, _ := io.ReadAll(r.Body)
		payload = string(b)
		return `{"choices":[{"message":{"content":"OK"}}]}`
	})
	a.http.Transport = mock
	a.cfg = testConfig(t, "https://example.invalid", "test")
	t.Setenv("LITE_TEST_MAIN", "SECRET")
	for k, v := range map[string]string{"USER.md": "pref", "MEMORY.md": "fact", "memory/2026-01-01.md": "旧日记不应载入"} {
		must(os.WriteFile(a.ws+k, []byte(v), 0600))
	}
	check(t, a.reply("local", "oldchat") == "OK" && strings.Contains(payload, "pref") && strings.Contains(payload, "fact") && !strings.Contains(payload, "旧日记不应载入") && !strings.Contains(payload, "SECRET"))
	a.db.Close()
	a = open(dir)
	defer a.db.Close()
	a.http.Transport = mock
	a.cfg = testConfig(t, "https://example.invalid", "test")
	a.reply("local", "next")
	check(t, strings.Contains(payload, "oldchat"))
	a.reply("local", "/new")
	must(os.WriteFile(a.ws+"SOUL.md", []byte("newpersona"), 0600))
	a.reply("local", "next chat")
	check(t, !strings.Contains(payload, "oldchat") && strings.Contains(payload, "newpersona") && !strings.Contains(payload, "2026-01-01") && strings.Contains(payload, "fact"))
	for i := 0; i < 13; i++ {
		if i == 10 {
			check(t, strings.Contains(a.reply("local", "/compact"), "已压缩"))
		}
		a.reply("local", fmt.Sprint(i))
	}
	check(t, strings.Contains(payload, "摘要") && a.num("select count(*) from turns") == 16)
}
