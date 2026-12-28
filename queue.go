package main

import (
	"fmt"
	"strings"
)

// Only navigation bypasses ordinary events. Selection remains ordered with chat.
func navigation(s string) bool {
	switch s {
	case "/help", "/start", "/model", "/model list", "/settings", "/sessions", "/usage", "/think", "/permissions", "/about":
		return true
	}
	cmd, _, _ := strings.Cut(s, " ")
	return cmd == "/models" || cmd == "/catalog" || cmd == "/vendors" || strings.HasPrefix(s, "/sessions page ")
}
func (a *app) queued(r string) ([]int, []string) {
	active := 0
	if v, ok := a.runs.Load(r); ok {
		active = v.(*run).event
	}
	rows, e := a.db.Query(`select id,input from events where route=? and state='pending' and id<>? and substr(input,1,1)<>'/' order by id limit 5`, r, active)
	must(e)
	defer rows.Close()
	var ids []int
	var titles []string
	for rows.Next() {
		var id int
		var text string
		must(rows.Scan(&id, &text))
		ids = append(ids, id)
		titles = append(titles, cut(strings.Join(strings.Fields(text), " "), 32))
	}
	must(rows.Err())
	return ids, titles
}

// One read feeds both the titles and the confirmation key. The key covers only the titles shown.
func (a *app) queueView(r string) (string, string, int) {
	ids, titles := a.queued(r)
	s := fmt.Sprintf("等待中的消息：%d", len(ids))
	key := ""
	if len(ids) > 0 {
		reason := "按接收顺序等待处理"
		if v, ok := a.runs.Load(r); ok {
			j := v.(*run)
			j.mu.Lock()
			reason = "上一任务尚未结束：" + cut(j.phase, 80)
			j.mu.Unlock()
		} else if a.num(`select count(*) from events where route=? and state in ('sending','ready')`, r) > 0 {
			reason = "等待前面的回复投递"
		}
		s += "\n" + reason + "\n" + strings.Join(titles, "\n")
		key = choiceKey(fmt.Sprint(ids) + "\n" + strings.Join(titles, "\n"))
		if !telegram(r) {
			s += "\n确认清空这些待处理消息：/dropqueue " + key
		}
	}
	return s, key, len(ids)
}
func (a *app) queueText(r string) string {
	s, _, _ := a.queueView(r)
	return s
}
func (a *app) dropQueue(r, key string) string {
	ids, titles := a.queued(r)
	if len(ids) == 0 || choiceKey(fmt.Sprint(ids)+"\n"+strings.Join(titles, "\n")) != key {
		return "队列已变化，未清空。请重新查看 /queue"
	}
	tx, e := a.db.Begin()
	must(e)
	defer tx.Rollback()
	for _, id := range ids {
		res, e := tx.Exec(`update events set state='cancelled' where route=? and id=? and state='pending' and not exists(select 1 from jobs where event=? and state='运行')`, r, id, id)
		must(e)
		n, e := res.RowsAffected()
		must(e)
		if n != 1 {
			return "队列已变化，未清空。请重新查看 /queue"
		}
	}
	must(tx.Commit())
	marks := make([]string, len(ids))
	args := []any{r}
	for i, id := range ids {
		marks[i] = "?"
		args = append(args, id)
	}
	var refs []string
	rows, e := a.db.Query(`select handle from events where route=? and id in (`+strings.Join(marks, ",")+`) and handle<>''`, args...)
	if e == nil {
		for rows.Next() {
			var ref string
			if rows.Scan(&ref) == nil {
				refs = append(refs, ref)
			}
		}
		rows.Close()
	}
	a.dropEventFiles(refs...)
	return fmt.Sprintf("已取消 %d 条排队消息。", len(ids))
}
