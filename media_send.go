package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"strings"
)

var methods = map[string]string{"image": "Photo", "video": "Video", "file": "Document", "voice": "Voice"}

func (j *run) sendMedia(x arguments) (string, error) {
	b := j.channel
	var ref string
	if !j.p.Tools || j.event <= 0 || b.Owner == "" || j.route != b.route() || methods[x.Kind] == "" || !fs.ValidPath(x.Path) || j.a.db.QueryRow("select handle from events where id=? and route=? and state in ('pending','receiving')", j.event, j.route).Scan(&ref) != nil {
		return "拒绝：仅限当前私聊和工作目录内的普通文件", nil
	}
	if !j.strictOK("发送附件", x) {
		return "拒绝：未批准", nil
	}
	root, e := os.OpenRoot(j.a.workDir())
	if e != nil {
		return "工作目录不可用", nil
	}
	defer root.Close()
	f, e := regular(root, x.Path)
	if e != nil {
		return "文件不可用", nil
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, mediaMax+1))
	if e != nil || len(data) == 0 || len(data) > mediaMax {
		return "读取失败、空文件或超过20 MiB", nil
	}
	name := safeName(path.Base(x.Path))
	key := fmt.Sprintf("%s:%x", x.Kind, sha256.Sum256(data))
	if j.sentMedia == nil {
		j.sentMedia = map[string]bool{}
	}
	if j.sentMedia[key] {
		return "本轮已尝试发送，禁止重复", nil
	}
	j.sentMedia[key] = true
	return j.effect("send_media:"+x.Kind, func() (string, error) {
		if b.Kind == "tg" {
			return j.telegramMedia(name, x.Kind, data)
		}
		return j.wxMedia(ref, name, x.Kind, data)
	})
}
func (j *run) telegramMedia(name, kind string, data []byte) (string, error) {
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	method := methods[kind]
	must(form.WriteField("chat_id", j.channel.Owner))
	part, e := form.CreateFormFile(strings.ToLower(method), name)
	if e != nil {
		return "创建附件失败", nil
	}
	_, e = part.Write(data)
	must(e)
	must(form.Close())
	q, e := http.NewRequestWithContext(j.ctx, "POST", j.channel.tg("send"+method), &buf)
	if e != nil {
		return "请求无效", nil
	}
	q.Header.Set("Content-Type", form.FormDataContentType())
	r, e := j.a.http.Do(q)
	if e == nil {
		defer r.Body.Close()
		var v struct {
			OK     bool
			Result struct{ Message_id int64 }
		}
		if r.StatusCode >= 400 && r.StatusCode < 500 {
			return "Telegram 拒绝附件，请检查格式与大小", nil
		}
		if r.StatusCode == 200 && json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&v) == nil && v.OK && v.Result.Message_id > 0 {
			return fmt.Sprint("已发送，消息号 ", v.Result.Message_id), nil
		}
	}
	return "", fmt.Errorf("附件发送结果未知，请核对后再发")
}
