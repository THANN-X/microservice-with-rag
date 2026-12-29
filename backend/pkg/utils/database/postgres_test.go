package database

// เทสต์กับ Postgres จริง: จำนวน connection, การยกเลิก query และ rollback เป็นพฤติกรรมของ driver + Postgres ใช้ตัวปลอมพิสูจน์ไม่ได้
//
// รัน: ตั้ง DATABASE_TEST_DSN ให้ชี้ database ไหนก็ได้ (ใช้แค่ schema ชั่วคราวของตัวเอง) แล้ว go test ./...

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("DATABASE_TEST_DSN")
	if dsn == "" {
		t.Skip("DATABASE_TEST_DSN not set")
	}
	db, err := ConnectPostgres(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// testTable สร้างตารางใน schema ของเทสต์เอง แล้วลบทิ้งตอนจบ คืนชื่อเต็มของตาราง
func testTable(t *testing.T, db *gorm.DB) string {
	t.Helper()
	schema := fmt.Sprintf("pkg_database_test_%d", time.Now().UnixNano())
	if err := db.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() { db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	table := schema + ".items"
	if err := db.Exec("CREATE TABLE " + table + " (id int PRIMARY KEY)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	return table
}

func countRows(t *testing.T, db *gorm.DB, table string) (n int64) {
	t.Helper()
	if err := db.Raw("SELECT count(*) FROM " + table).Scan(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// งานพร้อมกันมากกว่าที่ Postgres รับได้ (100) → ต้องต่อคิวจนเสร็จครบ ไม่ใช่ "too many clients"
func TestConnectPostgres_QueuesInsteadOfExhaustingServer(t *testing.T) {
	db := testDB(t)
	const jobs = 150

	errCh := make(chan error, jobs)
	var wg sync.WaitGroup
	for range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errCh <- db.Exec("SELECT pg_sleep(0.2)").Error
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
	}

	sqlDB, _ := db.DB()
	if s := sqlDB.Stats(); s.MaxOpenConnections != maxOpenConns || s.OpenConnections > maxOpenConns || s.WaitCount == 0 {
		t.Errorf("stats = %+v, want at most %d open and some jobs queued", s, maxOpenConns)
	}
}

// ctx หมดเวลากลาง transaction → ต้องเลิกทันที, ของที่เขียนไปแล้วหาย, connection กลับมาใช้ได้
func TestRunInTx_TimeoutCancelsAndRollsBack(t *testing.T) {
	db := testDB(t)
	table := testTable(t, db)
	h := NewTxHelper(db)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := h.RunInTx(ctx, func(txCtx context.Context) error {
		if err := h.GetDB(txCtx).Exec("INSERT INTO " + table + " VALUES (1)").Error; err != nil {
			return err
		}
		return h.GetDB(txCtx).Exec("SELECT pg_sleep(5)").Error
	})

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %v, want about 300ms", took)
	}
	if n := countRows(t, db, table); n != 0 {
		t.Errorf("rows = %d, want 0 (rolled back)", n)
	}
}

// panic กลาง transaction → rollback และคืน connection ไม่งั้น 20 ครั้งก็หมด pool
func TestRunInTx_PanicRollsBackAndReleasesConnection(t *testing.T) {
	db := testDB(t)
	table := testTable(t, db)
	h := NewTxHelper(db)

	for i := range maxOpenConns + 5 {
		func() {
			defer func() { _ = recover() }()
			_ = h.RunInTx(context.Background(), func(txCtx context.Context) error {
				h.GetDB(txCtx).Exec("INSERT INTO "+table+" VALUES (?)", i)
				panic("boom")
			})
		}()
	}

	if n := countRows(t, db, table); n != 0 {
		t.Errorf("rows = %d, want 0 (rolled back)", n)
	}
	sqlDB, _ := db.DB()
	if s := sqlDB.Stats(); s.InUse != 0 {
		t.Errorf("connections still in use = %d, want 0", s.InUse)
	}
}
