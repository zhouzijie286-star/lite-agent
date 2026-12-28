package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestM4ModelFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		want string
	}{{"offline", 0, "网络"}, {"rate", 429, "限流"}, {"auth", 401, "密钥"}, {"forbidden", 403, "权限"}} {
		t.Run(tc.name, func(t *testing.T) {
			a := fixture(t)
			calls := 0
			a.http.Transport = panelTransport(func(q *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					if tc.code == 0 {
						return nil, errors.New("offline memory-only")
					}
					return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader("memory-only"))}, nil
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"恢复成功"}}]}`))}, nil
			})
			got := a.reply("local", "你好")
			if !strings.Contains(got, tc.want) || strings.Contains(got, "memory-only") || calls != 1 {
				t.Errorf("wrong error class or retry: %q, %d", got, calls)
			}
			check(t, a.num("select count(*) from turns") == 0)
			check(t, a.reply("local", "恢复") == "恢复成功" && calls == 2)
		})
	}
}
func TestM4QueueReason(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	j, ok := a.start(r, 0)
	check(t, ok)
	defer j.finish()
	j.queued = 1
	j.phase = "等待批准 write"
	must(a.accept(b, []event{{ID: "2", From: b.Owner, Text: "等一会"}}, "2"))
	if !strings.Contains(a.reply(r, "/queue"), "等待批准") {
		t.Error("no queue reason")
	}
	status := a.reply(r, "/status")
	if !strings.Contains(status, "并发") || !strings.Contains(a.panel(r, "/status", status).text, "并发") {
		t.Error("missing concurrency reason")
	}
}

func TestM4ChannelFailureBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		code, want int
		label      string
	}{{"offline", 0, 5, "连接"}, {"rate", 429, 5, "限流"}, {"auth", 401, 1, "鉴权"}, {"wx", 200, 1, "鉴权"}, {"recover", 503, 3, "连接成功"}} {
		t.Run(tc.name, func(t *testing.T) {
			a := fixture(t)
			b := timerBot
			if tc.name == "wx" {
				b.Kind = "wx"
				b.Base = "https://wx.invalid"
			}
			calls := 0
			a.put(b.cursor(), "9")
			a.http.Transport = panelTransport(func(q *http.Request) (*http.Response, error) {
				calls++
				if calls > tc.want {
					t.Fatal("too many attempts")
				}
				if tc.code == 0 {
					return nil, errors.New(b.Token)
				}
				code := tc.code
				body := b.Token
				if tc.name == "wx" {
					body = `{"ret":-14,"errcode":-14}`
				}
				if tc.name == "recover" && calls == 3 {
					body = `{"ok":true,"result":[{"update_id":10}]}`
					code = 200
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var delays []time.Duration
			ok := a.receiveBatch(b, func(d time.Duration) { delays = append(delays, d) })
			status := a.get("health:" + b.Kind)
			if ok != (tc.name == "recover") || calls != tc.want || !strings.Contains(status, tc.label) || strings.Contains(status, b.Token) || len(delays) != tc.want-1 {
				t.Fatalf("unexpected result %v, calls %d, status %s", ok, calls, status)
			}
			if !ok {
				check(t, a.get(b.cursor()) == "9" && strings.Contains(status, "暂停"))
			} else {
				check(t, a.get(b.cursor()) == "11")
			}
			for i, d := range delays {
				check(t, d > 0 && d <= time.Minute && (i == 0 || d > delays[i-1]))
			}
		})
	}
}
