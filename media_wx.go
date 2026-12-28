package main

import (
	"bytes"
	"crypto/aes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const wxCDN = "https://novac2c.cdn.weixin.qq.com/c2c"

type wxPart struct {
	File_name, Aeskey, Text string
	Media                   struct{ Encrypt_query_param, Full_url, Aes_key string }
}
type wxItem struct {
	Type                                                     int
	Text_item, Image_item, Video_item, File_item, Voice_item wxPart
}

func (it wxItem) file() attachment {
	var p wxPart
	var k, n string
	switch it.Type {
	case 2:
		p, k, n = it.Image_item, "image", "image.jpg"
	case 3:
		p, k, n = it.Voice_item, "voice", "voice.silk"
	case 4:
		p, k, n = it.File_item, "file", it.File_item.File_name
	case 5:
		p, k, n = it.Video_item, "video", "video.mp4"
	default:
		return attachment{}
	}
	key := p.Media.Aes_key
	if p.Aeskey != "" {
		key = base64.StdEncoding.EncodeToString([]byte(p.Aeskey))
	}
	return attachment{Kind: k, Name: n, Key: key, ID: p.Media.Encrypt_query_param, URL: p.Media.Full_url}
}
func cdnAllowed(s string) bool {
	u, e := url.Parse(s)
	return e == nil && u.Scheme == "https" && u.User == nil && (u.Host == "novac2c.cdn.weixin.qq.com" || strings.HasSuffix(u.Host, ".cdn.weixin.qq.com"))
}

// iLink CDN wire format: AES-128 ECB, PKCS#7 padding. Keys never enter chat history.
func (a *app) wxDownload(x attachment) []byte {
	u := x.URL
	if x.ID != "" {
		u = wxCDN + "/download?encrypted_query_param=" + url.QueryEscape(x.ID)
	}
	if !cdnAllowed(u) {
		return nil
	}
	d := a.download(u)
	if len(d) == 0 || x.Key == "" {
		return d
	}
	key, e := base64.StdEncoding.DecodeString(x.Key)
	if e != nil {
		return nil
	}
	if len(key) == 32 {
		key, e = hex.DecodeString(string(key))
	}
	if e != nil || len(key) != 16 || len(d)%16 != 0 {
		return nil
	}
	block, _ := aes.NewCipher(key)
	for i := 0; i < len(d); i += 16 {
		block.Decrypt(d[i:i+16], d[i:i+16])
	}
	pad := int(d[len(d)-1])
	if pad < 1 || pad > 16 || !bytes.Equal(d[len(d)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return nil
	}
	return d[:len(d)-pad]
}
func (j *run) wxMedia(ref, name, kind string, d []byte) (string, error) {
	b := j.channel
	if ref == "" || read(j.a.dir+"secrets/"+ref) == "" {
		return "微信回复凭证缺失", nil
	}
	fallback := kind == "voice" && !bytes.HasPrefix(bytes.TrimPrefix(d, []byte{2}), []byte("#!SILK_V3"))
	if fallback {
		kind = "file"
	}
	typ := map[string]int{"image": 1, "video": 2, "file": 3, "voice": 4}[kind]
	itemType := map[string]int{"image": 2, "voice": 3, "file": 4, "video": 5}[kind]
	filekey, keyHex := randomID(), randomID()
	key, _ := hex.DecodeString(keyHex)
	pad := 16 - len(d)%16
	size := len(d) + pad
	digest := fmt.Sprintf("%x", md5.Sum(d))
	var res struct {
		Ret, Errcode                  int
		Upload_param, Upload_full_url string
	}
	if j.a.wx(b, "getuploadurl", obj{"filekey": filekey, "media_type": typ, "to_user_id": b.Owner, "rawsize": len(d), "rawfilemd5": digest, "filesize": size, "no_need_thumb": true, "aeskey": keyHex}, &res) != 200 || res.Ret != 0 || res.Errcode != 0 {
		return "微信申请上传失败", nil
	}
	u := res.Upload_full_url
	if res.Upload_param != "" && !cdnAllowed(u) {
		u = wxCDN + "/upload?encrypted_query_param=" + url.QueryEscape(res.Upload_param) + "&filekey=" + filekey
	}
	if !cdnAllowed(u) {
		return "微信上传地址无效", nil
	}
	buf := make([]byte, size)
	copy(buf, d)
	copy(buf[len(d):], bytes.Repeat([]byte{byte(pad)}, pad))
	block, _ := aes.NewCipher(key)
	for i := 0; i < size; i += 16 {
		block.Encrypt(buf[i:i+16], buf[i:i+16])
	}
	q, e := http.NewRequestWithContext(j.ctx, "POST", u, bytes.NewReader(buf))
	if e != nil {
		return "微信上传地址错误", nil
	}
	q.Header.Set("Content-Type", "application/octet-stream")
	r, e := j.a.http.Do(q)
	if e != nil {
		return "微信上传失败", nil
	}
	r.Body.Close()
	param := r.Header.Get("x-encrypted-param")
	if r.StatusCode != 200 || param == "" || j.ctx.Err() != nil {
		return "微信上传未完成", nil
	}
	part := obj{"media": obj{"encrypt_query_param": param, "aes_key": base64.StdEncoding.EncodeToString([]byte(keyHex)), "encrypt_type": 1}}
	switch kind {
	case "image":
		part["mid_size"] = size
	case "file":
		part["file_name"] = name
		part["len"] = fmt.Sprint(len(d))
	case "video":
		part["video_size"] = size
		part["video_md5"] = digest
		part["play_length"] = 0
	case "voice":
		part["encode_type"] = 6
		part["sample_rate"] = 24000
		part["bits_per_sample"] = 16
		part["playtime"] = 0
	}
	state, _ := j.a.wxSend(b, ref, obj{"type": itemType, kind + "_item": part})
	switch state {
	case "sent":
		if fallback {
			return "非 SILK 音频，已按文件发送", nil
		}
		return "微信接口已接受附件", nil
	case "failed":
		return "微信拒绝附件", nil
	}
	return "", fmt.Errorf("微信附件发送结果未知，请核对后再发")
}
