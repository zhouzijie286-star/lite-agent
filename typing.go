package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"
)

// One indicator per active Telegram task. Never block a reply on this hint.
func (j *run) startTyping(b binding) {
	if b.Kind != "tg" || b.Owner == "" || b.Token == "" || j.event <= 0 || b.route() != j.route {
		return
	}
	go func() {
		// Avoid flashing for instant replies.
		timer := time.NewTimer(350 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-j.ctx.Done():
				return
			case <-timer.C:
			}
			if j.ctx.Err() != nil {
				return
			}
			// Telegram clears the hint after at most five seconds.
			timer.Reset(4 * time.Second)
			if !j.typingPulse(b) {
				return
			}
		}
	}()
}

// Stop indicating on a client error (including rate limiting); inference continues.
func (j *run) typingPulse(b binding) bool {
	ctx, cancel := context.WithTimeout(j.ctx, 2*time.Second)
	defer cancel()
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, b.tg("sendChatAction"), bytes.NewReader(encode(obj{"chat_id": b.Owner, "action": "typing"})))
	if err != nil {
		return false
	}
	q.Header.Set("Content-Type", "application/json")
	res, err := j.a.http.Do(q)
	if err != nil {
		return j.ctx.Err() == nil
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	return res.StatusCode < 400 || res.StatusCode >= 500
}
