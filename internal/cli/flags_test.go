package cli

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseFlags(t *testing.T) {
	fl, err := parseFlags(
		[]string{"copy", "~/Documents", "bd:backups", "--transfers", "4", "--checkers", "16", "--dry-run", "--include", "*.jpg", "--include=*.png", "--exclude", "*.tmp"},
		[]string{"transfers", "checkers", "include", "exclude"}, []string{"dry-run"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"copy", "~/Documents", "bd:backups"}; !reflect.DeepEqual(fl.args, want) {
		t.Errorf("args = %v, want %v", fl.args, want)
	}
	if want := map[string][]string{"transfers": {"4"}, "checkers": {"16"}, "include": {"*.jpg", "*.png"}, "exclude": {"*.tmp"}}; !reflect.DeepEqual(fl.values, want) {
		t.Errorf("values = %v, want %v", fl.values, want)
	}
	if fl.last("transfers") != "4" {
		t.Errorf("last = %q", fl.last("transfers"))
	}
	if fl.last("checkers") != "16" {
		t.Errorf("checkers = %q", fl.last("checkers"))
	}
	if !fl.bools["dry-run"] {
		t.Errorf("bools = %v", fl.bools)
	}
}

func TestParseFlags_RepeatedOptionKeepsOrder(t *testing.T) {
	// 过滤规则不按逗号拆分：rclone 里每个选项就是一条规则。
	fl, err := parseFlags([]string{"--exclude", "*.bak,*.tmp", "--exclude", "*.log"}, []string{"exclude"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"*.bak,*.tmp", "*.log"}; !reflect.DeepEqual(fl.values["exclude"], want) {
		t.Errorf("exclude = %v, want %v", fl.values["exclude"], want)
	}
}

func TestParseFlags_RepeatedScalarTakesLast(t *testing.T) {
	fl, err := parseFlags([]string{"--transfers", "2", "--transfers", "5"}, []string{"transfers"}, nil)
	if err != nil || fl.last("transfers") != "5" {
		t.Fatalf("fl = %+v, %v", fl, err)
	}
}

func TestParseFlags_DoubleDashEndsOptions(t *testing.T) {
	fl, err := parseFlags([]string{"--", "--dry-run", "-x"}, []string{}, []string{"dry-run"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"--dry-run", "-x"}; !reflect.DeepEqual(fl.args, want) || fl.bools["dry-run"] {
		t.Errorf("args = %v, bools = %v", fl.args, fl.bools)
	}
}

func TestParseFlags_ShortBoolFlag(t *testing.T) {
	fl, err := parseFlags([]string{"bd:", "-l"}, nil, []string{"l"})
	if err != nil || !fl.bools["l"] || len(fl.args) != 1 {
		t.Fatalf("fl = %+v, %v", fl, err)
	}
}

func TestParseFlags_Errors(t *testing.T) {
	for _, args := range [][]string{
		{"--transfers"},
		{"--checkers"},
		{"--dry-run=yes"},
		{"--nope"},
		{"copy", "--progress"}, // 已去除的选项
	} {
		if _, err := parseFlags(args, []string{"transfers"}, []string{"dry-run"}); err == nil {
			t.Errorf("%v 应该报错", args)
		}
	}
}

func TestMain_ExitCodesAndMessages(t *testing.T) {
	setConfig := func() string {
		dir := t.TempDir()
		t.Setenv("CDSYNC_CONFIG_DIR", dir)
		return dir
	}
	run := func(args ...string) (int, string) {
		var out, errOut strings.Builder
		code := Main(t.Context(), args, &out, &errOut)
		return code, out.String() + errOut.String()
	}

	if code, out := run(); code != exitOK || !strings.Contains(out, "用法") {
		t.Errorf("无参数: code %d, out %q", code, out)
	}
	if code, _ := run("--version"); code != exitOK {
		t.Errorf("--version: code %d", code)
	}
	if code, out := run("nope"); code != exitCannotStart || !strings.Contains(out, "未知的命令") {
		t.Errorf("未知命令: code %d, out %q", code, out)
	}

	setConfig()
	t.Setenv("BAIDU_APP_KEY", "")
	t.Setenv("BAIDU_SECRET_KEY", "")
	if code, out := run("about"); code != exitCannotStart || !strings.Contains(out, "BAIDU_APP_KEY") {
		t.Errorf("缺少环境变量: code %d, out %q", code, out)
	}

	t.Setenv("BAIDU_APP_KEY", "ak")
	t.Setenv("BAIDU_SECRET_KEY", "sk")
	if code, out := run("about"); code != exitCannotStart || !strings.Contains(out, "cdsync login") {
		t.Errorf("未登录: code %d, out %q", code, out)
	}
	if code, out := run("copy", t.TempDir(), "bd:"); code != exitCannotStart || !strings.Contains(out, "cdsync login") {
		t.Errorf("未登录时 copy: code %d, out %q", code, out)
	}

	src := t.TempDir()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"copy", src, "bd:", "--transfers", "9"}, "--transfers"},
		{[]string{"copy", src, "bd:", "--transfers", "0"}, "--transfers"},
		{[]string{"copy", src, "bd:", "--transfers", "x"}, "--transfers"},
		{[]string{"copy", src, "bd:", "--checkers", "0"}, "--checkers"},
		{[]string{"copy", src, "bd:", "--checkers", "33"}, "--checkers"},
		{[]string{"copy", src, "bd:", "--checkers", "x"}, "--checkers"},
		{[]string{"copy", src, "bd:", "--checkers="}, "--checkers 的值不能为空"},
		{[]string{"copy", src, "/tmp"}, "bd:"},
		{[]string{"copy", src, "bd:../x"}, ".."},
		{[]string{"copy", src, "bd:a", "bd:b"}, "用法"},
		{[]string{"copy", filepath.Join(src, "..", "nope"), "bd:"}, "源目录不存在"},
		{[]string{"copy", src, "bd:", "--include", "a["}, "无效"},
		{[]string{"copy", src, "bd:", "--exclude", ""}, "无效"},
	} {
		code, out := run(c.args...)
		if code != exitCannotStart || !strings.Contains(out, c.want) {
			t.Errorf("%v: code %d, out %q; want 包含 %q", c.args, code, out, c.want)
		}
	}

	// 边界值合法：不能报 --checkers 的错误（没有令牌，会停在登录提示）。
	for _, v := range []string{"1", "32"} {
		code, out := run("copy", src, "bd:", "--checkers", v, "--dry-run")
		if code != exitCannotStart || strings.Contains(out, "--checkers") {
			t.Errorf("--checkers %s: code %d, out %q", v, code, out)
		}
	}
}
