package service

import (
	"errors"
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	opt, args, err := ParseArgs([]string{
		"-name", "gate-relay", "-no-start", "-bin-dir=/tmp/bin",
		"-role=relay", "-addr", ":7990", "-register-token", "abc def",
	})
	if err != nil {
		t.Fatal(err)
	}
	if opt.Name != "gate-relay" || opt.Start || opt.BinDir != "/tmp/bin" {
		t.Fatalf("unexpected options: %+v", opt)
	}
	want := []string{"-role=relay", "-addr", ":7990", "-register-token", "abc def"}
	if strings.Join(args, "|") != strings.Join(want, "|") {
		t.Fatalf("app args = %q, want %q", args, want)
	}
}

func TestParseArgsSeparatorAndHelp(t *testing.T) {
	opt, args, err := ParseArgs([]string{"-force", "--", "-name", "not-an-option"})
	if err != nil {
		t.Fatal(err)
	}
	if !opt.Force {
		t.Fatal("-force was not parsed")
	}
	if strings.Join(args, "|") != "-name|not-an-option" {
		t.Fatalf("app args = %q", args)
	}
	if _, _, err := ParseArgs([]string{"-h"}); !errors.Is(err, ErrHelp) {
		t.Fatalf("-h error = %v, want ErrHelp", err)
	}
}

func TestSystemdQuote(t *testing.T) {
	cases := map[string]string{
		``:        `""`,
		`simple`:  `"simple"`,
		`a b`:     `"a b"`,
		`a\b`:     `"a\\b"`,
		`a"b`:     `"a\"b"`,
		`$HOME%i`: `"$$HOME%%i"`,
	}
	for in, want := range cases {
		got, err := systemdQuote(in)
		if err != nil {
			t.Fatalf("systemdQuote(%q): %v", in, err)
		}
		if got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
	if _, err := systemdQuote("a\nb"); err == nil {
		t.Error("newline should be rejected")
	}
}

func TestRenderUnit(t *testing.T) {
	opt, err := DefaultOptions()
	if err != nil {
		t.Fatal(err)
	}
	opt.Name, opt.User, opt.WorkDir = "gate", "root", "/opt/gate"
	unit, err := RenderUnit(opt, "/usr/local/bin/home-gate", []string{
		"-role=relay", "-register-token", "6$M%T",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[Unit]", "Description=Home Gate", "User=root", "WorkingDirectory=/opt/gate",
		`ExecStart="/usr/local/bin/home-gate" "-role=relay" "-register-token" "6$$M%%T"`,
		"Restart=on-failure", "WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
}

func TestValidate(t *testing.T) {
	opt, err := DefaultOptions()
	if err != nil {
		t.Fatal(err)
	}
	opt.Name = "home-gate.service"
	if err := validate(&opt, nil); err != nil {
		t.Fatal(err)
	}
	if opt.Name != "home-gate" {
		t.Fatalf("name = %q, want home-gate", opt.Name)
	}
	opt.Name = "../evil"
	if err := validate(&opt, nil); err == nil {
		t.Fatal("invalid service name should be rejected")
	}
}
