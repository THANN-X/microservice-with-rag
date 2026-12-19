package health

import (
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
)

func TestServerConfig_FillsOnlyUnsetTimeouts(t *testing.T) {
	got := ServerConfig(fiber.Config{WriteTimeout: time.Minute, AppName: "x"})

	if got.ReadTimeout != ReadTimeout || got.IdleTimeout != IdleTimeout {
		t.Errorf("Read/Idle = %v/%v, want defaults %v/%v", got.ReadTimeout, got.IdleTimeout, ReadTimeout, IdleTimeout)
	}
	if got.WriteTimeout != time.Minute {
		t.Errorf("WriteTimeout = %v, want caller's 1m kept", got.WriteTimeout)
	}
	if got.AppName != "x" {
		t.Errorf("AppName = %q, want other fields kept", got.AppName)
	}
}

// IdleTimeout 120s ต้องไม่ทำให้ graceful shutdown รอ keep-alive connection ที่ว่างอยู่
func TestServerConfig_ShutdownDoesNotWaitForIdleKeepAlive(t *testing.T) {
	app := fiber.New(ServerConfig(fiber.Config{DisableStartupMessage: true}))
	app.Get("/ping", func(c *fiber.Ctx) error { return c.SendString("pong") })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go app.Listener(ln) //nolint:errcheck

	// ยิง request แล้วเก็บ connection ไว้ใน pool ของ client (keep-alive, idle)
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := client.Get("http://" + ln.Addr().String() + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body) //nolint:errcheck
	resp.Body.Close()

	start := time.Now()
	if err := app.ShutdownWithTimeout(ShutdownTimeout); err != nil {
		t.Fatalf("ShutdownWithTimeout: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("shutdown took %v with an idle keep-alive conn, want it closed right away", d)
	}
}
