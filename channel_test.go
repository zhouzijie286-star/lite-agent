package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRecovery(t *testing.T) {
	dir := t.TempDir() + "/app"
	a := open(dir)
	b := binding{"tg", "123", "42", "token", ""}
	batch := []event{{"1", "43", "stranger", "", nil}, {"2", "42", "hello", "", nil}, {"3", "42", "/pair abc", "", nil}}
	a.accept(b, batch, "4")
	a.db.Close()
	a = open(dir)
	defer a.db.Close()
	a.accept(b, batch, "4")
	check(t, a.get(b.cursor()) == "4" && a.num("select count(*) from events") == 1)
	a.exec("update events set state='sending'")
	a.recoverSends()
	check(t, a.num("select count(*) from events where state='unknown'") == 1)
	p := pair{code: "abc", until: time.Now().Add(time.Minute)}
	check(t, !p.take(event{"1", "u", "wrong", "", nil}) && p.take(event{"2", "u", "/pair abc", "", nil}) && !p.take(event{"3", "v", "/pair abc", "", nil}))
}
func TestRoutes(t *testing.T) {
	a := open(t.TempDir() + "/app")
	defer a.db.Close()
	a.cfg = testConfig(t, "https://model.invalid", "test")
	var wg sync.WaitGroup
	var mu sync.Mutex
	var calls []string
	a.http.Transport = wire(func(r *http.Request) string {
		b, _ := io.ReadAll(r.Body)
		s := string(b)
		mu.Lock()
		calls = append(calls, s)
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "getUpdates"):
			return `{"ok":true,"result":[{"update_id":10,"message":{"from":{"id":42},"chat":{"type":"private","id":42},"text":"TGonly"}}]}`
		case strings.HasSuffix(r.URL.Path, "getupdates"):
			return `{"ret":0,"get_updates_buf":"next","msgs":[{"message_id":3,"from_user_id":"user","message_type":1,"context_token":"hidden","item_list":[{"type":1,"text_item":{"text":"WXonly"}}]}]}`
		case r.URL.Host == "model.invalid":
			if strings.Contains(s, "hidden") || strings.Contains(s, "TGonly") == strings.Contains(s, "WXonly") || !strings.Contains(s, "shared") {
				t.Error("leak")
			}
			if strings.Contains(s, "WXonly") {
				return `{"choices":[{"message":{"content":"WXout"}}]}`
			}
			return `{"choices":[{"message":{"content":"TGout"}}]}`
		case strings.HasSuffix(r.URL.Path, "sendMessage"):
			if !strings.Contains(s, "TGout") {
				t.Error("tg")
			}
			return `{"ok":true,"result":{"message_id":8}}`
		case strings.HasSuffix(r.URL.Path, "sendmessage"):
			if !strings.Contains(s, "WXout") || !strings.Contains(s, "hidden") {
				t.Error("wx")
			}
			return `{"ret":0}`
		}
		panic(errors.New("unexpected"))
	})
	save(a.ws+"USER.md", []byte("shared"))
	for _, b := range []binding{{"tg", "123", "42", "key", ""}, {"wx", "bot", "user", "key", "https://ilinkai.weixin.qq.com"}} {
		wg.Add(1)
		go func() { defer wg.Done(); events, c, e := a.poll(b, ""); must(e); a.accept(b, events, c); a.drain(b) }()
	}
	wg.Wait()
	check(t, len(calls) == 6 && a.num("select count(*) from events where state='sent'") == 2)
}

func TestDropQueueRemovesContext(t *testing.T) {
	a := fixture(t)
	r := "r"
	save(a.dir+"secrets/binding-token", []byte("keep"))
	a.exec("insert into events(route,input,handle,state) values(?,?,?,'pending')", r, "queued", "ctx1")
	a.exec("insert into events(route,input,handle,state) values(?,?,?,'pending')", r, "live", "ctx2")
	save(a.dir+"secrets/ctx1", []byte("context"))
	save(a.dir+"secrets/ctx1.media", []byte("meta"))
	save(a.dir+"secrets/ctx2", []byte("live-context"))
	_, key, n := a.queueView(r)
	check(t, n == 2)
	a.exec("update events set state='receiving' where handle='ctx2'")
	check(t, strings.Contains(a.task(r, "/dropqueue "+key), "已变化"))
	_, key, _ = a.queueView(r)
	check(t, strings.Contains(a.task(r, "/dropqueue "+key), "已取消"))
	_, e1 := os.Stat(a.dir + "secrets/ctx1")
	_, e2 := os.Stat(a.dir + "secrets/ctx2")
	check(t, os.IsNotExist(e1) && e2 == nil && read(a.dir+"secrets/binding-token") == "keep")
	a.exec("update events set state='unknown' where handle='ctx2'")
	a.sweepEventFiles()
	_, e2 = os.Stat(a.dir + "secrets/ctx2")
	check(t, os.IsNotExist(e2) && read(a.dir+"secrets/binding-token") == "keep")
}
