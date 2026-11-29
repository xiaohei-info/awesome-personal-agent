package packs

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

var han = regexp.MustCompile(`\p{Han}`)

// 英文部署按文件替换（§16.2）：内置包里带中文的文件都要有英文版，英文版里没有中文，也没有原文里不存在的文件；
// 根目录不列 i18n，它不是一个包。
func TestEnglishOverlayIsComplete(t *testing.T) {
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".go") {
			return err
		}
		b, _ := tree.ReadFile(p)
		if en, ok := strings.CutPrefix(p, i18nDir+"/en/"); ok {
			if han.Match(b) {
				t.Errorf("%s: english file contains Chinese", p)
			}
			if _, err := fs.Stat(tree, en); err != nil {
				t.Errorf("%s: no original %s", p, en)
			}
		} else if !strings.HasPrefix(p, i18nDir+"/") && han.Match(b) {
			if _, err := fs.Stat(tree, i18nDir+"/en/"+p); err != nil {
				t.Errorf("%s: no english version", p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"zh", "en"} {
		ents, err := fs.ReadDir(For(lang), ".")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if e.Name() == i18nDir {
				t.Errorf("%s: root lists %s", lang, i18nDir)
			}
		}
	}
	zh, _ := FS.ReadFile("injection/templates/envelope.md")
	en, _ := For("en").ReadFile("injection/templates/envelope.md")
	if !han.Match(zh) || han.Match(en) {
		t.Fatalf("zh %q / en %q", zh, en)
	}
}
