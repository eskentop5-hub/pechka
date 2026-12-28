package main

import "testing"

func TestVersions(t *testing.T) {
	for mc, want := range map[string]string{"1.21.1": "21.1.", "1.21": "21.0.", "26.4": "26.4.0.", "26.4.1": "26.4.1."} {
		if g := neoPrefix(mc); g != want {
			t.Errorf("%s: %s", mc, g)
		}
	}
	vs := []string{"21.1.9", "21.1.269", "21.10.5", "26.4.0.34-beta", "26.4.0.9-beta", "26.1.0.0-alpha.1+snapshot-1", "26.3.0.0-beta", "26.3.0.119"}
	for mc, want := range map[string]string{"1.21.1": "21.1.269", "26.4": "26.4.0.34-beta", "26.3": "26.3.0.119", "26.1": "", "1.21.10": "21.10.5"} {
		if g := pickNeo(vs, mc); g != want {
			t.Errorf("%s: %q", mc, g)
		}
	}
	if cmpVer("1.9", "1.20.1") >= 0 || cmpVer("26.1", "1.21.11") <= 0 || cmpVer("1.18", "1.18.0") != 0 {
		t.Error("cmpVer")
	}
}

func TestProps(t *testing.T) {
	for _, s := range []string{"Ночь с Крампусом", `a\b "q"`, "🔥 огонь", ""} {
		if g := propUnescape(propEscape(s)); g != s {
			t.Errorf("%q -> %q -> %q", s, propEscape(s), g)
		}
	}
}

func TestKnock(t *testing.T) {
	for msg, want := range map[string]string{
		"Disconnecting com.mojang.authlib.GameProfile@1a[id=x,name=Friend_1,properties={},legacy=false] (/127.0.0.1:5): You are not white-listed on this server!": "Friend_1",
		"Disconnecting Friend_1 (/127.0.0.1:5): You are not white-listed on this server!":                                                                         "Friend_1",
		"GameProfile[id=x, name=Bob, properties={}] (/127.0.0.1:5) lost connection: translation{key='multiplayer.disconnect.not_whitelisted', args=[]}":           "Bob",
		"<Evil> Bob (/1): You are not white-listed on this server!":                                                                                               "",
		"Bob joined the game": "",
	} {
		if g := knockName(msg); g != want {
			t.Errorf("%q -> %q", msg, g)
		}
	}
}
