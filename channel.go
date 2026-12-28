package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type binding struct{ Kind, Account, Owner, Token, Base string }
type event struct {
	ID, From, Text, Handle string
	Media                  []attachment
}
type pair struct {
	code  string
	until time.Time
}

func (p *pair) take(e event) bool {
	if p.code == "" || time.Now().After(p.until) || e.From == "" || e.Text != "/pair "+p.code {
		return false
	}
	p.code = ""
	return true
}
func (b binding) route() string  { return string(encode([]string{b.Kind, b.Account, b.Owner})) }
func (b binding) cursor() string { return "cursor:" + b.Kind + ":" + b.Account }
func (b binding) tg(method string) string {
	return "https://api.telegram.org/bot" + b.Token + "/" + method
}
func randomID() string {
	v := make([]byte, 16)
	_, e := rand.Read(v)
	must(e)
	return fmt.Sprintf("%x", v)
}
func wxHeaders(token string) map[string]string {
	h := map[string]string{"iLink-App-Id": "bot", "iLink-App-ClientVersion": "196609"}
	if token != "" {
		v := make([]byte, 4)
		_, e := rand.Read(v)
		must(e)
		h["X-WECHAT-UIN"] = base64.StdEncoding.EncodeToString([]byte(fmt.Sprint(binary.BigEndian.Uint32(v))))
		h["AuthorizationType"] = "ilink_bot_token"
		h["Authorization"] = "Bearer " + token
	}
	return h
}
func (a *app) wx(b binding, m string, in obj, out any) int {
	in["base_info"] = obj{"channel_version": "3.0.1", "bot_agent": "LiteAgent/0.1"}
	return a.request(b.Base+"/ilink/bot/"+m, in, wxHeaders(b.Token), out)
}

var offline = errors.New("渠道连接失败，请检查网络或重新绑定")

var channelAuth = errors.New("渠道鉴权失效，请重新绑定")
var channelRate = errors.New("渠道限流")

func pollFailure(code int) error {
	switch code {
	case 401, 403:
		return channelAuth
	case 429:
		return channelRate
	}
	return offline
}
func (a *app) poll(b binding, c string) ([]event, string, error) {
	var list []event
	if b.Kind == "tg" {
		var res struct {
			OK     bool
			Result []struct {
				Update_ID      int64
				Callback_query struct {
					ID, Data string
					From     struct {
						ID     int64
						Is_bot bool
					}
					Message struct {
						Message_id int64
						Chat       struct {
							ID   int64
							Type string
						}
					}
				}
				Message struct {
					From struct {
						ID     int64
						Is_bot bool
					}
					Chat struct {
						ID   int64
						Type string
					}
					Text, Caption                                                 string
					Photo                                                         []tgFile
					Document, Voice, Video, Audio, Video_note, Animation, Sticker tgFile
				}
			}
		}
		offset, _ := strconv.ParseInt(c, 10, 64)
		if code := a.request(b.tg("getUpdates"), obj{"offset": offset, "timeout": 30, "allowed_updates": []string{"message", "callback_query"}}, nil, &res); code != 200 || !res.OK {
			return nil, c, pollFailure(code)
		}
		for _, u := range res.Result {
			c = fmt.Sprint(u.Update_ID + 1)
			if q := u.Callback_query; q.ID != "" {
				if q.From.ID > 0 && !q.From.Is_bot && q.Message.Chat.Type == "private" && q.Message.Chat.ID == q.From.ID && fmt.Sprint(q.From.ID) == b.Owner && strings.HasPrefix(q.Data, "/") {
					v := event{ID: fmt.Sprint(u.Update_ID), From: b.Owner, Text: q.Data}
					if q.Message.Message_id > 0 {
						v.Handle = fmt.Sprint(q.Message.Message_id)
					}
					list = append(list, v)
					var ack obj
					a.request(b.tg("answerCallbackQuery"), obj{"callback_query_id": q.ID}, nil, &ack)
				}
				continue
			}
			m := u.Message
			if m.Chat.Type != "private" || m.From.ID <= 0 || m.From.Is_bot || m.Chat.ID != m.From.ID {
				continue
			}
			v := event{ID: fmt.Sprint(u.Update_ID), From: fmt.Sprint(m.From.ID), Text: m.Text}
			if v.From == b.Owner && b.Owner != "" {
				var photo tgFile
				if len(m.Photo) > 0 {
					photo = m.Photo[len(m.Photo)-1]
				}
				for _, x := range []struct {
					k string
					f tgFile
				}{{"image", photo}, {"video", m.Animation}, {"file", m.Sticker}, {"file", m.Document}, {"voice", m.Voice}, {"video", m.Video}, {"voice", m.Audio}, {"video", m.Video_note}} {
					if x.f.File_id != "" {
						v.Media = []attachment{{Kind: x.k, Name: x.f.File_name, ID: x.f.File_id, Size: x.f.File_size}}
						v.Text = m.Caption
						break
					}
				}
			}
			list = append(list, v)
		}
	} else {
		var res struct {
			Ret             *int
			Errcode         int
			Get_updates_buf string
			Msgs            []struct {
				Message_id                            json.Number
				Message_type                          int
				From_user_id, Group_id, Context_token string
				Item_list                             []wxItem
			}
		}
		code := a.wx(b, "getupdates", obj{"get_updates_buf": c}, &res)
		if res.Errcode == -14 || res.Ret != nil && *res.Ret == -14 {
			return nil, c, channelAuth
		}
		if code != 200 || res.Ret == nil || *res.Ret != 0 || res.Errcode != 0 {
			return nil, c, pollFailure(code)
		}
		if res.Get_updates_buf != "" {
			c = res.Get_updates_buf
		}
		for _, m := range res.Msgs {
			if m.Group_id != "" || m.Message_type != 1 || m.From_user_id == "" || m.Message_id == "" {
				continue
			}
			v := event{ID: string(m.Message_id), From: m.From_user_id, Handle: m.Context_token}
			for _, it := range m.Item_list {
				if it.Type == 1 {
					v.Text += it.Text_item.Text
					continue
				}
				if v.From == b.Owner && b.Owner != "" {
					x := it.file()
					if x.Kind != "" {
						if x.Kind == "voice" && x.ID == "" && x.URL == "" && it.Voice_item.Text != "" {
							v.Text += "[微信转写] " + it.Voice_item.Text
						} else {
							v.Media = append(v.Media, x)
						}
					}
				}
			}
			list = append(list, v)
		}
	}
	return list, c, nil
}
func (a *app) accept(b binding, list []event, c string) error {
	var created []string
	defer func() {
		for _, path := range created {
			os.Remove(path)
		}
	}()
	store := func(path string, data []byte) error {
		if err := saveAtomic(path, data); err != nil {
			return err
		}
		created = append(created, path)
		return nil
	}
	// Reject sensitive timer commands before saving inbound events. The credential
	// lookup needs the sole DB connection, so do not run it inside the transaction.
	for i, v := range list {
		if b.Kind == "tg" && v.Handle != "" && strings.HasPrefix(v.Text, "/schedule ") {
			list[i].Text = "/schedule"
			continue
		}
		if v.From == b.Owner && strings.HasPrefix(v.Text, "/schedule ") && (diaryPrivate.MatchString(v.Text) || (&run{a: a}).redact(v.Text) != v.Text || b.Token != "" && strings.Contains(v.Text, b.Token)) {
			list[i].Text = "/schedule rejected"
		}
	}
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var immediate []int
	for _, v := range list {
		if b.Owner == "" || v.From != b.Owner || (len(v.Media) == 0 && strings.HasPrefix(v.Text, "/pair")) || v.ID == "" {
			continue
		}
		ref := ""
		if len(v.Media) > 0 {
			v.Text = "[收到附件] " + v.Text
		}
		// TG callbacks carry the original message ID, not a WeChat credential.
		if b.Kind == "tg" && v.Handle != "" && len(v.Media) == 0 {
			ref = "edit:" + v.Handle
		} else if v.Handle != "" || len(v.Media) > 0 {
			ref = randomID()
		}
		r, e := tx.Exec("insert or ignore into events(route,native,input,handle)values(?,?,?,?)", b.route(), v.ID, v.Text, ref)
		if e != nil {
			return e
		}
		n, e := r.RowsAffected()
		if e != nil {
			return e
		}
		if n == 1 && (control(v.Text) || navigation(v.Text)) {
			id, e := r.LastInsertId()
			if e != nil {
				return e
			}
			_, e = tx.Exec("update events set state='control' where id=?", id)
			if e != nil {
				return e
			}
			immediate = append(immediate, int(id))
		}
		if n == 1 && ref != "" && !strings.HasPrefix(ref, "edit:") {
			if e = store(a.dir+"secrets/"+ref, []byte(v.Handle)); e != nil {
				return e
			}
			if len(v.Media) > 0 {
				if e = store(a.dir+"secrets/"+ref+".media", encode(v.Media)); e != nil {
					return e
				}
			}
		}
	}
	_, e = tx.Exec("replace into kv values(?,?)", b.cursor(), c)
	if e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	created = nil
	for _, id := range immediate {
		a.dispatch(b, id)
	}
	return nil
}
func (a *app) recoverSends() {
	a.exec("update events set state='unknown' where state in ('sending','control')")
}
func (a *app) dropEventFiles(refs ...string) {
	for _, ref := range refs {
		if ref == "" || strings.HasPrefix(ref, "edit:") || strings.Contains(ref, "/") {
			continue
		}
		os.Remove(a.dir + "secrets/" + ref)
		os.Remove(a.dir + "secrets/" + ref + ".media")
	}
}
func (a *app) sweepEventFiles() {
	rows, e := a.db.Query(`select handle from events where handle<>'' and state in ('sent','failed','cancelled','unknown')`)
	if e != nil {
		return
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if rows.Scan(&ref) == nil {
			refs = append(refs, ref)
		}
	}
	a.dropEventFiles(refs...)
}
func (a *app) deliver(b binding, input, text, ref string) (string, string) {
	if b.Kind == "tg" {
		panel := a.panel(b.route(), input, text)
		origin := ""
		if strings.HasPrefix(ref, "edit:") {
			origin = b.route() + ":" + strings.TrimPrefix(ref, "edit:")
		}
		path := a.panels.navigate(origin, input, &panel)
		if len(panel.items) == 0 {
			path = nil
		}
		text = panel.text
		if origin != "" && len([]rune(text)) <= 3600 {
			mid, err := strconv.ParseInt(strings.TrimPrefix(ref, "edit:"), 10, 64)
			if err == nil && mid > 0 {
				state := a.editPanel(b, mid, panel)
				if state == "sent" {
					a.panels.remember(origin, path)
				}
				if state != "missing" {
					return state, fmt.Sprint(mid)
				}
			}
		}
		msg := tgText{body: text}
		if !strings.HasPrefix(input, "/") {
			msg = markdown(text)
		}
		last := ""
		for _, part := range msg.parts() {
			var markup any
			if last == "" {
				markup = keyboard(panel.items)
			}
			state, id := a.sendPart(b, part, ref, markup)
			if state != "sent" {
				return state, last
			}
			if last == "" {
				a.panels.remember(b.route()+":"+id, path)
			}
			last = id
		}
		if last == "" {
			return "failed", ""
		}
		return "sent", last
	}
	return a.send(b, text, ref, nil)
}
func (a *app) send(b binding, text, ref string, markup any) (string, string) {
	return a.sendPart(b, tgText{body: text}, ref, markup)
}
func (a *app) sendPart(b binding, part tgText, ref string, markup any) (string, string) {
	return a.sendWithLimit(b, part, ref, markup, 3)
}
func (a *app) sendWithLimit(b binding, part tgText, ref string, markup any, attempts int) (string, string) {
	text := part.body
	if b.Kind != "tg" && len([]rune(text)) > 1900 {
		text = cut(text, 1850) + "\n回复过长，完整内容保留在本地。"
	}
	if b.Kind == "tg" {
		var r struct {
			OK         bool
			Result     struct{ Message_id int64 }
			Parameters struct{ Retry_after int }
		}
		for i := 0; i < attempts; i++ {
			payload := obj{"chat_id": b.Owner, "text": text}
			if markup != nil {
				payload["reply_markup"] = markup
			}
			if len(part.spans) > 0 {
				payload["entities"] = part.spans
				payload["link_preview_options"] = obj{"is_disabled": true}
			}
			code := a.request(b.tg("sendMessage"), payload, nil, &r)
			// Only a definitive rejection can fall back. Never resend on timeout.
			if code == 400 && len(part.spans) > 0 && i+1 < attempts {
				part.spans = nil
				continue
			}
			if code == 200 && r.OK && r.Result.Message_id != 0 {
				return "sent", fmt.Sprint(r.Result.Message_id)
			}
			if code == 429 && i+1 < attempts {
				time.Sleep(time.Duration(5<<i) * time.Second)
				continue
			}
			if code >= 400 && code < 500 {
				return "failed", ""
			}
			break
		}
	} else {
		if ref == "" {
			return "failed", ""
		}
		return a.wxSend(b, ref, obj{"type": 1, "text_item": obj{"text": text}})
	}
	return "unknown", ""
}
func (a *app) wxSend(b binding, ref string, item obj) (string, string) {
	raw, err := os.ReadFile(a.dir + "secrets/" + ref)
	token := string(raw)
	if err != nil || token == "" {
		return "failed", ""
	}
	var r struct {
		Ret     *int
		Errcode int
	}
	id := randomID()
	code := a.wx(b, "sendmessage", obj{"msg": obj{"from_user_id": "", "to_user_id": b.Owner, "client_id": id, "message_type": 2, "message_state": 2, "context_token": token, "item_list": []obj{item}}}, &r)
	if code == 200 && r.Ret != nil {
		if *r.Ret == 0 && r.Errcode == 0 {
			return "sent", "ret=0;client=" + id
		}
		return "failed", ""
	}
	return "unknown", ""
}

// Do not replay an event after a panic: an external effect may already have happened.
func (a *app) eventFailure(b binding, id int) {
	if recover() == nil {
		return
	}
	fmt.Println(b.Kind, id, "处理异常，未重试")
	_, _ = a.db.Exec(`update events set state='unknown' where route=? and id=? and state in ('pending','receiving','control','ready','sending','control_ready')`, b.route(), id)
	_, _ = a.db.Exec(`update effects set state='unknown' where event=? and state='started'`, id)
}
func (a *app) dispatch(b binding, id int) {
	defer a.eventFailure(b, id)
	var text, ref string
	must(a.db.QueryRow("select input,handle from events where id=? and route=?", id, b.route()).Scan(&text, &ref))
	answer := a.process(b.route(), text, id)
	go a.transmit(b, id, ref, answer)
}
func (a *app) drain(b binding) {
	for {
		var id int
		var text, state, ref string
		e := a.db.QueryRow("select id,input,state,handle from events where route=? and state in ('pending','ready') order by id limit 1", b.route()).Scan(&id, &text, &state, &ref)
		if e == sql.ErrNoRows || e != nil && strings.Contains(e.Error(), "database is closed") {
			return
		}
		must(e)
		if !a.processEvent(b, id, text, state, ref) {
			return
		}
	}
}
func (a *app) processEvent(b binding, id int, text, state, ref string) bool {
	defer a.eventFailure(b, id)
	if state == "pending" {
		a.receive(b, text, id, ref)
	}
	a.transmit(b, id, ref, "")
	return true
}
func (a *app) transmit(b binding, id int, ref, text string) {
	defer func() {
		if v := recover(); v != nil && !strings.Contains(fmt.Sprint(v), "database is closed") {
			panic(v)
		}
	}()
	r, e := a.db.Exec("update events set state='sending' where id=? and state='ready'", id)
	must(e)
	n, e := r.RowsAffected()
	must(e)
	if n != 1 {
		return
	}
	var input string
	must(a.db.QueryRow("select input from events where id=?", id).Scan(&input))
	if text == "" {
		must(a.db.QueryRow("select answer from events where id=?", id).Scan(&text))
	}

	status, receipt := a.deliver(b, input, text, ref)
	// Keep the stop receipt verbatim; pending messages are not stopped.
	if status == "sent" && input == "/stop" && text == idleStopReply {
		if ids, _ := a.queued(b.route()); len(ids) > 0 {
			a.send(b, fmt.Sprintf("仍有 %d 条消息排队，将继续处理。查看：/queue", len(ids)), ref, nil)
		}
	}
	a.exec("update events set state=?,receipt=?,handle='' where id=?", status, receipt, id)
	a.dropEventFiles(ref)
	fmt.Println(b.Kind, id, status)
}
