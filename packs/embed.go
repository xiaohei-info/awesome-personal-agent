// Package packs 随发行嵌入内置能力包（附录 C.1）。每个子目录是一个包：pack.yaml、prompts/、views/、templates/。
// 包目录里是中文原文；i18n/en/<包>/ 下放同一路径的英文版，部署语言为英文时逐个文件替换（§16.2）。
package packs

import (
	"embed"
	"io/fs"
)

//go:embed all:*
var tree embed.FS

// i18nDir 放各语言的译文，不是一个包，列根目录时不列出。
const i18nDir = "i18n"

// Tree 是一种语言的内置包根：读文件时先取该语言的译文，没有译文的文件取中文原文。
type Tree struct {
	lang string // 空表示中文原文
}

// FS 是中文原文（单元测试与中文部署用）；按部署语言取用 For。
var FS = Tree{}

// For 返回部署语言对应的内置包根；"en" 以外一律为中文原文。
func For(lang string) Tree {
	if lang == "en" {
		return Tree{lang: lang}
	}
	return FS
}

func (t Tree) path(name string) string {
	if t.lang != "" && name != "." {
		p := i18nDir + "/" + t.lang + "/" + name
		if st, err := fs.Stat(tree, p); err == nil && !st.IsDir() {
			return p
		}
	}
	return name
}

func (t Tree) Open(name string) (fs.File, error) { return tree.Open(t.path(name)) }

func (t Tree) ReadFile(name string) ([]byte, error) { return tree.ReadFile(t.path(name)) }

// ReadDir 按原文的目录列出（译文与原文同名），根目录不列 i18n。
func (t Tree) ReadDir(name string) ([]fs.DirEntry, error) {
	ents, err := tree.ReadDir(name)
	if err != nil || name != "." {
		return ents, err
	}
	out := ents[:0:0]
	for _, e := range ents {
		if e.Name() != i18nDir {
			out = append(out, e)
		}
	}
	return out, nil
}
