package logs

import (
	"errors"
	"strings"
	"testing"
)

func TestProtect(t *testing.T) {
	want := errors.New("db down")
	if err := Protect("job", func() error { return want }); !errors.Is(err, want) {
		t.Fatalf("error ปกติต้องผ่านออกมาเหมือนเดิม: got %v", err)
	}
	if err := Protect("job", func() error { return nil }); err != nil {
		t.Fatalf("got %v, want nil", err)
	}

	err := Protect("job", func() error {
		var m map[string]int
		m["x"] = 1 // panic: assignment to entry in nil map
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "job: panic") {
		t.Fatalf("panic ต้องกลายเป็น error: got %v", err)
	}
}

func TestRecover_KeepsProcessAlive(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer Recover("goroutine")
		panic("boom")
	}()
	<-done // ถ้าดักไม่ได้ process ของเทสต์จะดับไปเลย ไม่มาถึงบรรทัดนี้
}
