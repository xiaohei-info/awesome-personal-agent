package domain

import (
	"net/url"
	"regexp"
	"strings"
)

// 投递正文里的链接用 Markdown 写法（事项 id 藏在链接里，§7.4）；只能看文字的出口用 StripLinks 去掉链接只留文字。

var mdLink = regexp.MustCompile(`\[([^\[\]]*)\]\((?:https?://|/)[^()\s]*\)`)

// MDLink 是一个 Markdown 链接；文字里的方括号与换行换掉，免得截断链接。
func MDLink(text, url string) string {
	text = strings.NewReplacer("[", "【", "]", "】", "\n", " ", "\r", " ").Replace(text)
	return "[" + text + "](" + url + ")"
}

// StripLinks 把 Markdown 链接换成它的文字。
func StripLinks(s string) string { return mdLink.ReplaceAllString(s, "$1") }

// NormalizeText case-folds s and collapses its whitespace: the form titles, topics and subjects are compared in
// (merge keys §9.3, blocked topics and duplicate interests §6.3, §7.4).
func NormalizeText(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// NormalizeLink lowercases the scheme and host and drops the fragment and trailing slashes of the path; a link that does
// not parse is compared as normalized text (merge keys §9.3, feed notice ids §7.4).
func NormalizeLink(l string) string {
	l = strings.TrimSpace(l)
	u, err := url.Parse(l)
	if err != nil || u.Host == "" {
		return NormalizeText(l)
	}
	u.Scheme, u.Host, u.Fragment = strings.ToLower(u.Scheme), strings.ToLower(u.Host), ""
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String()
}
