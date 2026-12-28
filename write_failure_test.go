package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestWriteFailureIsLocal(t *testing.T) {
	for _, dir := range []string{"backups", "workspace/memory"} {
		t.Run(dir, func(t *testing.T) {
			a := fixture(t)
			path := "workspace/SOUL.md"
			if dir != "backups" {
				path = "workspace/memory/test.md"
			}
			old := read(a.dir + path)
			must(os.Rename(a.dir+dir, a.dir+"offline"))
			a.notices.Store("local", func(s string) { a.task("local", "/approve "+strings.Fields(s)[1]) })
			a.http.Transport = wire(func(q *http.Request) string {
				if q.URL.Host == "model.invalid" {
					return toolResponse("write", string(encode(obj{"path": path, "text": "new"})))
				}
				return `{"ret":0}`
			})
			if got := a.reply("local", "write"); !strings.Contains(got, "失败") || strings.Contains(got, a.dir) {
				t.Fatal(got)
			}
			check(t, read(a.dir+path) == old && a.num("select count(*) from jobs where state='失败'") == 1)
			b := binding{"wx", "bot", "1", "fake", "https://ilinkai.weixin.qq.com"}
			must(a.accept(b, []event{{ID: "1", From: "1", Handle: "ctx", Text: "/status"}}, "2"))
			wait := time.Now().Add(2 * time.Second)
			for time.Now().Before(wait) && a.num("select count(*) from events where state='sent'") < 1 {
				time.Sleep(10 * time.Millisecond)
			}
			check(t, a.num("select count(*) from events where state='sent'") == 1)
		})
	}
}
func TestWorkerFailureNoReplay(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	must(a.accept(b, []event{{ID: "1", From: "42", Text: "work"}}, "2"))
	n := 0
	a.http.Transport = wire(func(q *http.Request) string { n++; panic("injected worker failure") })
	a.drain(b)
	a.drain(b)
	check(t, n == 1 && a.num("select count(*) from events where state='unknown'") == 1 && a.num("select count(*) from jobs where state='失败'") == 1)
}

func TestApprovalSeesLaterWrite(t *testing.T) {
	a := fixture(t)
	a.put("policy:local", "strict")
	target := a.workDir() + "/note.txt"
	save(target, []byte("original"))
	a.notices.Store("local", func(s string) {
		save(target, []byte("changed while waiting"))
		a.task("local", "/approve "+strings.Fields(s)[1])
	})
	a.http.Transport = wire(func(q *http.Request) string {
		if q.URL.Host == "model.invalid" {
			return toolResponse("write", string(encode(obj{"path": "note.txt", "text": "from model"})))
		}
		return `{"ret":0}`
	})
	got := a.reply("local", "write")
	check(t, strings.Contains(got, "版本冲突") && read(target) == "changed while waiting")
}
