package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTelegramTyping(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	a.accept(b, []event{{ID: "1", From: "42", Text: "work"}}, "2")
	actions := make(chan bool, 4)
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	a.http.Transport = wire(func(q *http.Request) string {
		switch {
		case q.URL.Host == "model.invalid":
			close(started)
			select {
			case <-release:
			case <-q.Context().Done():
			}
			return `{"choices":[{"message":{"content":"done"}}]}`
		case strings.HasSuffix(q.URL.Path, "/sendChatAction"):
			var data map[string]string
			err := json.NewDecoder(q.Body).Decode(&data)
			actions <- err == nil && q.Method == "POST" && q.URL.String() == "https://api.telegram.org/botfake/sendChatAction" && len(data) == 2 && data["chat_id"] == "42" && data["action"] == "typing"
			return `{"ok":true,"result":true}`
		case strings.HasSuffix(q.URL.Path, "/sendMessage"):
			return `{"ok":true,"result":{"message_id":9}}`
		default:
			t.Error("unexpected request")
			return ""
		}
	})
	go func() { defer close(done); a.drain(b) }()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		<-done
	})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("model did not start")
	}
	select {
	case ok := <-actions:
		check(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("missing typing during inference")
	}
	close(release)
	<-done
	check(t, a.num("select count(*) from events where state='sent'") == 1)
}

type actionTransport func(*http.Request) (*http.Response, error)

func (f actionTransport) RoundTrip(q *http.Request) (*http.Response, error) { return f(q) }

func TestTypingRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := binding{"tg", "bot", "42", "fake", ""}
		a := &app{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		j := &run{a: a, ctx: ctx, cancel: cancel, route: b.route(), event: 1}
		calls := 0
		a.http.Transport = actionTransport(func(q *http.Request) (*http.Response, error) {
			calls++
			r, e := wire(func(*http.Request) string { return `{"ok":false,"parameters":{"retry_after":30}}` }).RoundTrip(q)
			r.StatusCode = 429
			return r, e
		})
		j.startTyping(b)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if calls != 1 || ctx.Err() != nil {
			t.Fatalf("typing must back off without stopping the task: calls=%d", calls)
		}
	})
}

func TestTypingStop(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	a.accept(b, []event{{ID: "1", From: "42", Text: "work"}}, "2")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		j := &run{a: a, ctx: ctx, cancel: cancel, route: b.route(), event: 1}
		a.runs.Store(j.route, j)
		started, stopped := 0, 0
		a.http.Transport = actionTransport(func(q *http.Request) (*http.Response, error) {
			started++
			<-q.Context().Done()
			stopped++
			return nil, q.Context().Err()
		})
		j.startTyping(b)
		time.Sleep(time.Second)
		synctest.Wait()
		check(t, started == 1 && stopped == 0)
		a.task(j.route, "/stop")
		synctest.Wait()
		check(t, stopped == 1)
		time.Sleep(8 * time.Second)
		synctest.Wait()
		check(t, started == 1)
	})
}

func TestTypingScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &app{}
		calls := 0
		a.http.Transport = wire(func(q *http.Request) string { calls++; return `{}` })
		b := binding{"tg", "bot", "42", "fake", ""}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		j := &run{a: a, ctx: ctx, route: b.route(), event: 1}
		j.startTyping(binding{"tg", "bot", "99", "fake", ""})
		wx := binding{"wx", "bot", "42", "fake", ""}
		j.route = wx.route()
		j.startTyping(wx)
		j.route = b.route()
		j.event = 0
		j.startTyping(b)
		quick, stop := context.WithCancel(ctx)
		k := &run{a: a, ctx: quick, route: b.route(), event: 1}
		k.startTyping(b)
		stop()
		time.Sleep(6 * time.Second)
		synctest.Wait()
		check(t, calls == 0)
	})
}

func TestTelegramTypingRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := binding{"tg", "bot", "42", "fake", ""}
		a := &app{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		j := &run{a: a, ctx: ctx, cancel: cancel, route: b.route(), event: 1}
		pulses := 0
		a.http.Transport = wire(func(q *http.Request) string {
			pulses++
			return `{"ok":true,"result":true}`
		})
		j.startTyping(b)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if pulses != 3 {
			t.Fatalf("long task: got %d typing requests, want 3", pulses)
		}
		cancel()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		check(t, pulses == 3)
	})
}
