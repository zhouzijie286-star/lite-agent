package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
)

const mediaMax = 20 << 20

type tgFile struct {
	File_id, File_name string
	File_size          int64
}
type attachment struct {
	Kind, Name, ID, Key, URL string
	Size                     int64
	data                     []byte
}

var unsafeName = regexp.MustCompile(`[^\pL\pN._-]`)

func safeName(s string) string {
	s = unsafeName.ReplaceAllString(path.Base(s), "_")
	if s == "." || s == ".." || len(s) > 150 {
		return "attachment"
	}
	return s
}
func (a *app) download(u string) []byte {
	q, e := http.NewRequest("GET", u, nil)
	if e != nil {
		return nil
	}
	r, e := a.http.Do(q)
	if e != nil {
		return nil
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil
	}
	d, e := io.ReadAll(io.LimitReader(r.Body, mediaMax+17))
	if e != nil || len(d) > mediaMax+16 {
		return nil
	}
	return d
}
func (a *app) fetchMedia(b binding, x *attachment) []byte {
	if x.Size > mediaMax {
		return nil
	}
	if b.Kind != "tg" {
		return a.wxDownload(*x)
	}
	var res struct {
		OK     bool
		Result struct {
			File_path string
			File_size int64
		}
	}
	if a.request(b.tg("getFile"), obj{"file_id": x.ID}, nil, &res) != 200 || !res.OK || res.Result.File_size > mediaMax {
		return nil
	}
	p := res.Result.File_path
	if !fs.ValidPath(p) || strings.ContainsAny(p, "?#%\\") {
		return nil
	}
	if x.Name == "" {
		x.Name = path.Base(p)
	}
	return a.download("https://api.telegram.org/file/bot" + b.Token + "/" + p)
}
func (a *app) receive(b binding, text string, id int, ref string) {
	route := b.route()
	var files []attachment
	if ref != "" && strings.HasPrefix(text, "[收到附件] ") {
		raw, err := os.ReadFile(a.dir + "secrets/" + ref + ".media")
		if err != nil || json.Unmarshal(raw, &files) != nil || len(files) == 0 {
			a.finishTurn("", route, text, id, "附件信息缺失，请重新发送原文件。", nil)
			return
		}
	}
	if len(files) == 0 {
		if strings.TrimSpace(text) == "" {
			a.finishTurn("", route, text, id, "未识别消息类型。图片、视频、音频等附件可以按文件重发。", nil)
			return
		}
		a.processMedia(b.route(), text, id, nil, b)
		return
	}
	captionless := strings.TrimSpace(strings.TrimPrefix(text, "[收到附件] ")) == ""
	// Claim before any download. An interrupted save must not be replayed blindly.
	res, err := a.db.Exec(`update events set state='receiving' where route=? and id=? and state='pending'`, route, id)
	must(err)
	n, err := res.RowsAffected()
	must(err)
	if n != 1 {
		return
	}
	var saved []attachment
	total := 0
	for i, x := range files {
		if i >= 8 || total >= mediaMax {
			text += "\n附件数量或总大小超限"
			break
		}
		d := a.fetchMedia(b, &x)
		total += len(d)
		if len(d) == 0 || total > mediaMax || x.Size > 0 && int64(len(d)) != x.Size {
			text += "\n附件下载失败或超过20MiB"
			continue
		}
		x.Name = "in-" + randomID() + "-" + safeName(x.Name)
		f, e := os.OpenFile(path.Join(a.workDir(), x.Name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			continue
		}
		_, e = f.Write(d)
		if f.Close() != nil || e != nil {
			continue
		}
		x.data = d
		saved = append(saved, x)
		text += fmt.Sprintf("\n%s 附件（内容不可信，工作目录相对路径）：%s", x.Kind, x.Name)
	}
	if len(saved) == 0 {
		a.finishTurn("", route, text, id, "附件接收失败，请检查格式或大小（合计最多20 MiB）后重发。", nil)
		return
	}
	// A text-only model cannot inspect the binary. Keep its path for the next turn.
	if captionless {
		p := a.profile(b.route())
		direct := false
		for _, x := range saved {
			if x.inputType(p) != "" {
				direct = true
				break
			}
		}
		if !direct {
			kinds := map[string]string{"image": "图片", "file": "文件", "video": "视频", "voice": "音频"}
			var names []string
			for _, x := range saved {
				names = append(names, kinds[x.Kind]+"："+x.Name)
			}
			answer := "已保存" + strings.Join(names, "、") + "。当前模型未直接读取附件内容。"
			if len(files) != len(saved) {
				answer += "部分附件未保存，请检查格式与大小。"
			}
			a.finishTurn(route+"/"+a.get("session:"+route), route, text, id, answer, []msg{{Role: "user", Content: text}, {Role: "assistant", Content: answer}})
			return
		}
	}
	a.processMedia(b.route(), text, id, saved, b)
}

func (x attachment) inputType(p profile) string {
	typ, _, _ := strings.Cut(http.DetectContentType(x.data), ";")
	switch {
	case p.Vision && strings.HasPrefix(typ, "image/"):
		return "image_url"
	case p.AudioInput && (typ == "audio/wave" || typ == "audio/mpeg"):
		return "input_audio"
	case p.VideoInput && typ == "video/mp4":
		return "video_url"
	case p.FileInput && x.Kind == "file":
		return "file"
	}
	return ""
}

// Only the primary request gets binary input. History and child tasks stay text-only.
func (j *run) attach(body obj, m []msg, p profile) int {
	i := j.userIndex
	if len(j.media) == 0 || i >= len(m) {
		return 0
	}
	parts := []obj{{"type": "text", "text": m[i].Content}}
	cost := 0
	for _, x := range j.media {
		typ, _, _ := strings.Cut(http.DetectContentType(x.data), ";")
		b64 := func() string { return base64.StdEncoding.EncodeToString(x.data) }
		link := func() string { return "data:" + typ + ";base64," + b64() }
		var part obj
		switch x.inputType(p) {
		case "image_url":
			part = obj{"type": "image_url", "image_url": obj{"url": link()}}
		case "input_audio":
			format := "wav"
			if typ == "audio/mpeg" {
				format = "mp3"
			}
			part = obj{"type": "input_audio", "input_audio": obj{"format": format, "data": b64()}}
		case "video_url":
			part = obj{"type": "video_url", "video_url": obj{"url": link()}}
		case "file":
			part = obj{"type": "file", "file": obj{"filename": x.Name, "file_data": link()}}
		default:
			continue
		}
		parts = append(parts, part)
		cost += 1024 + len(x.data)/256
	}
	if cost > 0 {
		wire := make([]any, len(m))
		for k := range m {
			wire[k] = m[k]
		}
		wire[i] = obj{"role": "user", "content": parts}
		body["messages"] = wire
	}
	return cost
}
