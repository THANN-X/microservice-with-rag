package database

import (
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// เพดาน connection ต่อ 1 service (1 process)
//
// WHY ต้องจำกัด? ค่าเริ่มต้นของ Go คือไม่จำกัด → คนเข้าพร้อมกัน 100 คน = ขอ 100 connection
//
//	แต่ Postgres รับได้ 100 ใบ "รวมทุก service" (max_connections) → service เดียวแย่งจนตัวอื่นต่อไม่ได้
//	(FATAL: sorry, too many clients already) มีเพดานแล้ว คนที่เกินรอคิวในหลักมิลลิวินาทีแทนการพัง
//
// WHY 20? auth + product + order + cart = 4 x 20 = 80 เหลือ ~17 ให้ psql / pgAdmin / backup
//
//	(Postgres กันไว้ให้ superuser อีก 3) → ถ้าเพิ่ม service หรือรันหลาย replica ต้องลดค่านี้หรือเพิ่ม max_connections
//
// IMPORTANT: มีเพดานแล้ว ใน RunInTx ต้องใช้ txCtx กับทุก query — ถ้าเผลอใช้ ctx ตัวนอกจะไปขอ connection ใบที่สอง
//
//	20 transaction ที่ต่างรอใบที่สองพร้อมกัน = ค้างรอกันเองไม่จบ
const (
	maxOpenConns = 20
	// maxIdleConns: เก็บไว้ใช้ซ้ำ (ค่าเริ่มต้น 2 → ช่วงคนเยอะต้องเปิด/ปิดใหม่ตลอด)
	maxIdleConns = 10
	// connMaxIdleTime: ว่างนานเกินนี้คืนให้ Postgres
	connMaxIdleTime = 5 * time.Minute
	// connMaxLifetime: เปลี่ยนใบใหม่เป็นระยะ กัน connection เก่าที่ตายไปแล้ว (เช่น DB ย้ายเครื่อง) ค้างใน pool
	connMaxLifetime = 30 * time.Minute
)

// ConnectPostgres establishes a connection to a PostgreSQL database using the provided DSN.
//
// WHY TranslateError: true
//   - ถ้าไม่เปิด GORM จะคืน error ดิบจาก driver (เช่น "SQLSTATE 23505") ซึ่ง
//     Repository เช็คได้แค่ด้วยการ match string — เปราะและผูกกับ driver
//   - เปิดแล้ว GORM จะแปลงเป็น sentinel error มาตรฐาน (gorm.ErrDuplicatedKey,
//     gorm.ErrForeignKeyViolated) ให้ใช้ errors.Is() ได้ตรงๆ
//   - จำเป็นสำหรับการแยก "ข้อมูลซ้ำ" (ควรเป็น 409) ออกจาก "DB พัง" (500)
//     ไม่งั้น unique violation จะกลายเป็น 500 Internal Server Error หมด
func ConnectPostgres(dsn string) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		DryRun:         false,
		TranslateError: true,
	})
	if err != nil {
		return nil, err
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(maxOpenConns)
	sqlDB.SetMaxIdleConns(maxIdleConns)
	sqlDB.SetConnMaxIdleTime(connMaxIdleTime)
	sqlDB.SetConnMaxLifetime(connMaxLifetime)
	return db, nil
}
