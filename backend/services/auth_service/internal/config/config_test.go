package config

import "testing"

func load(t *testing.T, env map[string]string) (cfg *Config, panicked any) {
	t.Helper()
	base := map[string]string{"DB_PASSWORD_AUTH": "x", "GOOGLE_CLIENT_ID": "shop.apps.googleusercontent.com", "COOKIE_SECURE": ""}
	for k, v := range env {
		base[k] = v
	}
	for k, v := range base {
		t.Setenv(k, v)
	}
	defer func() { panicked = recover() }()
	return LoadConfig(), nil
}

// ไม่มี client ID = ตรวจไม่ได้ว่า token ออกให้ใคร → ต้องไม่ start
func TestLoadConfig_RequiresGoogleClientID(t *testing.T) {
	for _, v := range []string{"", "   "} {
		if _, p := load(t, map[string]string{"GOOGLE_CLIENT_ID": v}); p == nil {
			t.Errorf("GOOGLE_CLIENT_ID=%q: LoadConfig must panic", v)
		}
	}
}

func TestLoadConfig_CookieSecure(t *testing.T) {
	for v, want := range map[string]bool{"": true, "true": true, "false": false} {
		cfg, p := load(t, map[string]string{"COOKIE_SECURE": v})
		if p != nil || cfg.CookieSecure != want {
			t.Errorf("COOKIE_SECURE=%q: got %+v panic=%v, want %v", v, cfg, p, want)
		}
	}
	if _, p := load(t, map[string]string{"COOKIE_SECURE": "yes please"}); p == nil {
		t.Error("ค่าที่อ่านไม่ออกต้องหยุด ไม่เดา")
	}
}
