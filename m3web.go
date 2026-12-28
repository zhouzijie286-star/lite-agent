package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// No ambient cookies or proxies. Block link-local metadata on each dial.
func webDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(addr)
	if e != nil {
		return nil, e
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if e != nil {
		return nil, e
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if !allowedIP(ip) {
			continue
		}
		conn, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
	}
	return nil, errors.New("地址不可用")
}
func allowedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsLinkLocalUnicast() && !ip.IsMulticast() && !ip.IsUnspecified() && ip.String() != "100.100.100.200" && ip.String() != "fd00:ec2::254"
}
func safeURL(u *url.URL) bool {
	if u.User != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" {
		return false
	}
	ip, e := netip.ParseAddr(u.Hostname())
	return e != nil || allowedIP(ip)
}

var tags = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script>|<style\b[^>]*>.*?</style>|<[^>]*>`)

const defaultSearch = "https://html.duckduckgo.com/html/?q={query}"

func validSearch(template string) bool {
	if len(template) > 1024 || strings.Count(template, "{query}") != 1 || strings.Contains(template, "#") {
		return false
	}
	u, err := url.Parse(template)
	if err != nil || u.Scheme != "https" || !safeURL(u) || !validEndpoint("https://"+u.Host) {
		return false
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && (!ip.IsGlobalUnicast() || ip.IsPrivate()) {
		return false
	}
	for _, part := range strings.Split(u.RawQuery, "&") {
		k, v, ok := strings.Cut(part, "=")
		if ok && k != "" && v == "{query}" {
			return true
		}
	}
	return false
}

func (j *run) setSearchEngine(template string) (string, error) {
	if !j.p.Tools {
		return "拒绝：工具未启用", nil
	}
	if template == "default" {
		template = ""
	} else if !validSearch(template) {
		return "无效搜索地址，请使用 HTTPS 和独立的 {query} 查询参数值", nil
	}
	target := template
	if target == "" {
		target = defaultSearch
	}
	if !j.approve("切换本聊天搜索引擎，后续搜索词将发往新地址", arguments{URL: target}, "search") {
		return "拒绝：未批准", nil
	}
	return j.effect("set_search_engine", func() (string, error) {
		key := "search_url:" + j.route
		j.a.put(key, template)
		if j.a.get(key) != template {
			return "搜索配置未保存", nil
		}
		return "已更新当前聊天的搜索引擎：" + target, nil
	})
}

func (j *run) searchURL(query string) string {
	template := j.a.get("search_url:" + j.route)
	if template == "" {
		template = defaultSearch
	}
	return strings.Replace(template, "{query}", url.QueryEscape(query), 1)
}

func (j *run) web(name string, x arguments) (string, error) {
	if name == "web_search" {
		if strings.TrimSpace(x.Query) == "" {
			return "空查询", nil
		}
		x.URL = j.searchURL(x.Query)
	}
	u, e := url.Parse(x.URL)
	if e != nil || !safeURL(u) {
		return "拒绝网址", nil
	}
	return j.effect(name, func() (string, error) {
		if j.a.get("policy:"+j.route) == "strict" && !j.approve("严格模式 "+name, x, x.URL) {
			return "拒绝：未批准", nil
		}
		req, e := http.NewRequestWithContext(j.ctx, "GET", u.String(), nil)
		if e != nil {
			return "无效网址", nil
		}
		client := http.Client{Timeout: time.Duration(j.p.RequestSeconds) * time.Second, Transport: &http.Transport{DialContext: webDial, DisableKeepAlives: true, MaxResponseHeaderBytes: 65536}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 9 || !safeURL(req.URL) {
				return http.ErrUseLastResponse
			}
			req.Header.Del("Referer")
			return nil
		}}
		res, e := client.Do(req)
		if e != nil {
			return "网页连接失败", nil
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fmt.Sprintf("网页 HTTP %d", res.StatusCode), nil
		}
		data, e := io.ReadAll(io.LimitReader(res.Body, int64(j.p.WebBytes)+1))
		if e != nil || len(data) > j.p.WebBytes {
			return "网页过大或读取失败", nil
		}
		return extract(string(data)), nil
	})
}
func extract(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(s, " "))), " ")
}
