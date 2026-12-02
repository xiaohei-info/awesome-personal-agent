package mail

import "testing"

func TestParseReadBlankLineInsideHeaders(t *testing.T) {
	in := "From: a@b.c\nSubject: hi\n\nMessage-ID: <m1@x>\nContent-Type: text/plain\n\nBODY\n\nmore"
	id, _, hs, body, err := parseRead(in)
	if err != nil || id != "<m1@x>" || len(hs) != 4 || body != "BODY\n\nmore" {
		t.Fatalf("id=%q hs=%v body=%q err=%v", id, hs, body, err)
	}
	// 正文里恰好出现 "Subject:" 已见过的头：仍是正文；缺 Message-ID 仍报错。
	if _, _, _, _, err := parseRead("Subject: hi\n\nSubject: x\nbody"); err == nil {
		t.Fatal("want missing Message-ID error")
	}
}
