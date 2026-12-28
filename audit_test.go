package main

import (
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuditApproval(t *testing.T) {
	for _, fail := range []int{2, 4, 0} {
		a := fixture(t)
		b := binding{"tg", "bot", "42", "fake", ""}
		j, _ := a.start(b.route(), 0)
		j.channel = b
		calls := 0
		j.notify = func(s string) { a.send(b, s, "", nil) }
		a.http.Transport = wire(func(q *http.Request) string {
			calls++
			raw, _ := io.ReadAll(q.Body)
			if strings.Contains(string(raw), "请核对上方") {
				a.task(b.route(), "/approve "+j.ticket)
			}
			if calls == fail {
				return `{}`
			}
			return `{"ok":true,"result":{"message_id":1}}`
		})
		ok := j.approve("test", arguments{Text: strings.Repeat("字", 7100)}, "v")
		j.finish()
		if ok != (fail == 0) || fail > 0 && calls != fail || j.ticket != "" {
			t.Errorf("fail=%d calls=%d approved=%v", fail, calls, ok)
		}
	}
}
func TestAuditClaim(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	a.accept(b, []event{{ID: "1", From: "42", Media: []attachment{{Kind: "file", ID: "x"}}}}, "2")
	started := false
	a.http.Transport = wire(func(q *http.Request) string {
		if strings.HasSuffix(q.URL.Path, "getFile") {
			started = true
			if strings.Contains(a.dropQueue(b.route(), choiceKey("[1]")), "已取消") {
				t.Error("claimed attachment dropped")
			}
			return `{"ok":true,"result":{"file_path":"files/test.txt"}}`
		}
		if strings.HasSuffix(q.URL.Path, "test.txt") {
			return "hello"
		}
		return `{"ok":true,"result":{"message_id":9}}`
	})
	a.drain(b)
	check(t, started && a.num("select count(*) from turns") == 1)
	a.accept(b, []event{{ID: "2", From: "42", Media: []attachment{{Kind: "file", ID: "y"}}}}, "3")
	check(t, strings.Contains(a.dropQueue(b.route(), choiceKey("[2]\n[收到附件]")), "已取消"))
	started = false
	a.drain(b)
	check(t, !started && a.num("select count(*) from turns") == 1)
	wait := time.Now().Add(2 * time.Second)
	for time.Now().Before(wait) && a.num("select count(*) from events where id=1 and state='sent'") < 1 {
		time.Sleep(10 * time.Millisecond)
	}
}
func TestAuditQueuedStop(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "1", "fake", ""}
	var mu sync.Mutex
	var msgs []string
	a.http.Transport = wire(func(q *http.Request) string {
		p, _ := io.ReadAll(q.Body)
		mu.Lock()
		msgs = append(msgs, string(p))
		mu.Unlock()
		return `{"ok":true,"result":{"message_id":1}}`
	})
	a.accept(b, []event{{ID: "1", From: "1", Text: "work"}, {ID: "2", From: "1", Text: "/stop"}}, "3")
	waitDelivery(t, a)
	mu.Lock()
	defer mu.Unlock()
	check(t, len(msgs) == 2 && strings.Contains(msgs[0], idleStopReply) && strings.Contains(msgs[1], "/queue") && a.num("select count(*) from events where state='pending'") == 1)
}
func TestAuditResults(t *testing.T) {
	a := fixture(t)
	j, _ := a.start("local", 0)
	k := "result:" + j.id + ":p"
	a.put(k, "long")
	a.put("result:other:x", "other")
	j.finish()
	if a.get(k) != "" || a.get("result:other:x") == "" {
		t.Error("task cleanup")
	}
	a.db.Close()
	again := open(strings.TrimSuffix(a.dir, "/"))
	defer again.db.Close()
	check(t, again.get("result:other:x") == "")
}
func TestAuditBudget(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	j.p.Vision = true
	j.media = []attachment{{Kind: "image", data: []byte("\xff\xd8\xfftest")}}
	a.http.Transport = wire(func(q *http.Request) string {
		p, _ := io.ReadAll(q.Body)
		check(t, strings.Contains(string(p), "data:image/jpeg"))
		return `{"usage":{"prompt_tokens":12,"completion_tokens":9},"choices":[{"message":{"content":"ok"}}]}`
	})
	for range 2 {
		_, e := j.requestModel(j.p, []msg{{Role: "user", Content: "photo"}}, nil, true)
		must(e)
	}
	if j.used != 42 {
		t.Fatalf("used=%d", j.used)
	}
}

func TestPartialUsageKeepsReserve(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{"input only", `{"usage":{"prompt_tokens":12},"choices":[{"message":{"content":"ok"}}]}`},
		{"output only", `{"usage":{"completion_tokens":9},"choices":[{"message":{"content":"ok"}}]}`},
		{"none", `{"choices":[{"message":{"content":"ok"}}]}`},
		{"explicit zero", `{"usage":{"prompt_tokens":0,"completion_tokens":0},"choices":[{"message":{"content":"ok"}}]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := fixture(t)
			j := a.newRun("local")
			defer j.cancel()
			a.http.Transport = wire(func(q *http.Request) string { return tt.body })
			before := 0
			_, e := j.requestModel(j.p, []msg{{Role: "user", Content: "hi"}}, nil, false)
			must(e)
			if j.used <= before {
				t.Fatalf("reserve released: used=%d", j.used)
			}
			check(t, a.num("select count(*) from metering") == 0)
		})
	}
}
func TestAuditInboxIO(t *testing.T) {
	a := fixture(t)
	b := binding{"wx", "bot", "1", "fake", ""}
	batch := []event{{ID: "1", From: "1", Handle: "ctx", Text: "work"}}
	must(os.Rename(a.dir+"secrets", a.dir+"hold"))
	func() {
		defer func() {
			if recover() != nil {
				t.Error("inbox write panic")
			}
		}()
		a.accept(b, batch, "2")
	}()
	check(t, a.get(b.cursor()) == "" && a.num("select count(*) from events") == 0)
	must(os.Rename(a.dir+"hold", a.dir+"secrets"))
	a.accept(b, batch, "2")
	check(t, a.get(b.cursor()) == "2" && a.num("select count(*) from events") == 1)
}
