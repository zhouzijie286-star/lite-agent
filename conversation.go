package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

func (a *app) lastTopic(s string) string {
	var body string
	var turn []msg
	if a.db.QueryRow("select body from turns where s=? order by id desc limit 1", s).Scan(&body) != nil || json.Unmarshal([]byte(body), &turn) != nil {
		return "新对话"
	}
	for i := len(turn) - 1; i >= 0; i-- {
		if turn[i].Role == "user" {
			return cut(strings.Join(strings.Fields(turn[i].Content), " "), 46)
		}
	}
	return "历史对话"
}
func (a *app) compactKey(r string) string {
	s := r + "/" + a.get("session:"+r)
	return choiceKey(fmt.Sprint(s, ":", a.profile(r).key(), ":", a.num("select coalesce(max(id),0) from turns where s=?", s), ":", a.summary(s).Through))
}
