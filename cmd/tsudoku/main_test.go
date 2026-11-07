package main

import (
	"reflect"
	"testing"
)

func TestLink(t *testing.T) {
	cfg := defaults()
	cfg.Server, cfg.ServerKey, cfg.PrivateKey = "[2001:db8::1]:443", "S-key_1", "P-key_2"
	cfg.PaddingRate, cfg.UDP, cfg.Mode = 0.25, false, "global"
	cfg.URL, cfg.Rules = "https://cdn.example/x?y=1", []string{"!DOMAIN,ad.example", "_+.example"}
	s, err := cfg.link()
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseLink(s)
	if err != nil || !reflect.DeepEqual(got, cfg) {
		t.Fatalf("%s\n%+v %v", s, got, err)
	}
	if _, err := parseLink("tsudoku://k:p@h:1?no-such-field=1"); err == nil {
		t.Fatal("unknown field accepted")
	}
}
