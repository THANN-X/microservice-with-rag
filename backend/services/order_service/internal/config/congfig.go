// WHAT: Configuration loader สำหรับ order_service
// WHY อ่านจาก Environment Variable?
//   - 12-Factor App: config ใน env ไม่ใช่ hardcode ใน code
//   - Docker/K8s ฉีด env ได้ง่าย ไม่ต้อง rebuild image
//   - getEnv pattern: fallback ค่า default สำหรับ local development
package config

import (
	"database"
	"errors"
	"fmt"
	"log"
	"order_service/internal/adapter/repository/postgres/entity"
	"os"
	"strings"

	"github.com/joho/godotenv"
	"gorm.io/gorm"
)

type Config struct {
	DBHost     string
	DBPort     string
	DBUser     string
	DBPassword string
	DBName     string
	// Stripe — ได้จาก https://dashboard.stripe.com → Developers → API keys
	// Test:  STRIPE_SECRET_KEY=sk_test_xxxx, STRIPE_WEBHOOK_SECRET=whsec_xxxx
	// Live:  STRIPE_SECRET_KEY=sk_live_xxxx, STRIPE_WEBHOOK_SECRET=whsec_xxxx
	StripeSecretKey     string
	StripeWebhookSecret string
	CatalogServiceURL   string // http://catalog-service-app:3005
}

// Loadconfig โหลด config จาก .env file (local dev) หรือ environment variables (prod)
func Loadconfig() *Config {
	_ = godotenv.Load() // ไม่ panic ถ้าไม่มี .env file

	getEnv := func(key, fallback string) string {
		if value, exists := os.LookupEnv(key); exists {
			return value
		}
		return fallback
	}

	// WHY host/port/user/dbname มี fallback แต่ password ไม่มี?
	//   - ค่าพวกนั้นไม่ใช่ความลับ ผิดก็แค่ต่อ DB ไม่ติด
	//   - password ตายตัวในโค้ด ใครอ่าน repo ก็รู้ → ต้องตั้งเอง ไม่งั้นหยุดตั้งแต่ start
	//   - Stripe key ว่างได้เฉพาะเมื่อตั้ง PAYMENT_GATEWAY=stub ไว้ชัดๆ (ดู validatePayment)
	cfg := &Config{
		DBHost:              getEnv("DB_HOST_ORDER", "localhost"),
		DBPort:              getEnv("DB_PORT_ORDER", "5432"),
		DBUser:              getEnv("DB_USER_ORDER", "myuser"),
		DBPassword:          os.Getenv("DB_PASSWORD_ORDER"),
		DBName:              getEnv("DB_NAME_ORDER", "order_db"),
		StripeSecretKey:     getEnv("STRIPE_SECRET_KEY", ""),
		StripeWebhookSecret: getEnv("STRIPE_WEBHOOK_SECRET", ""),
		CatalogServiceURL:   getEnv("CATALOG_SERVICE_URL", "http://localhost:3005"),
	}
	if cfg.DBPassword == "" {
		panic("DB_PASSWORD_ORDER is required")
	}
	if err := validatePayment(cfg.StripeSecretKey, cfg.StripeWebhookSecret, os.Getenv("PAYMENT_GATEWAY")); err != nil {
		panic(err.Error())
	}
	if isLiveStripeKey(cfg.StripeSecretKey) {
		log.Println("WARNING: STRIPE_SECRET_KEY is a LIVE key — real cards will be charged. Use sk_test_ for demos")
	}
	return cfg
}

// validatePayment ตรวจว่าตั้งค่า payment gateway ครบและตั้งใจ ก่อน service start
//
// WHY ต้อง fail fast ที่นี่?
//   - เดิมถ้าไม่มี STRIPE_SECRET_KEY จะสลับไปใช้ Stub เงียบๆ
//     Stub ตอบ SUCCESS ทุก charge และ webhook ไม่ตรวจลายเซ็น
//     → ใครก็ยิง JSON มาบอกว่า "order นี้จ่ายแล้ว" ได้ (fail-open)
//   - มี key แต่ไม่มี webhook secret → Stripe ตัดเงินสำเร็จ แต่ webhook ถูกปฏิเสธทุกครั้ง
//     → order ค้าง AWAITING_PAYMENT แล้ว PaymentTimeoutChecker ยกเลิกทิ้งใน 30 นาที
//   - ทั้งสองกรณี service start ได้ปกติ แล้วไปพังตอนลูกค้าจ่ายเงิน → ให้พังตอน start แทน
//
// Stub ยังใช้ได้ (local dev / demo ที่ไม่มี Stripe account) แต่ต้องเปิดเองด้วย PAYMENT_GATEWAY=stub
func validatePayment(stripeKey, webhookSecret, gateway string) error {
	switch {
	case gateway == "stub" && stripeKey != "":
		return errors.New("PAYMENT_GATEWAY=stub but STRIPE_SECRET_KEY is also set: unset one of them")
	case gateway == "stub":
		return nil
	case gateway != "":
		return fmt.Errorf("PAYMENT_GATEWAY=%q is not supported: leave it empty to use Stripe, or set it to \"stub\"", gateway)
	case stripeKey == "":
		return errors.New("STRIPE_SECRET_KEY is required (or set PAYMENT_GATEWAY=stub to use the fake gateway)")
	case webhookSecret == "":
		return errors.New("STRIPE_WEBHOOK_SECRET is required when STRIPE_SECRET_KEY is set: without it every payment webhook is rejected")
	}
	return nil
}

// isLiveStripeKey — sk_live_ / rk_live_ (restricted key) = ตัดเงินจริง
func isLiveStripeKey(key string) bool {
	return strings.HasPrefix(key, "sk_live_") || strings.HasPrefix(key, "rk_live_")
}

func (c *Config) GetDSN() string {
	return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=disable",
		c.DBHost, c.DBPort, c.DBUser, c.DBPassword, c.DBName)
}

// OpenDatabase เชื่อม DB และ run AutoMigrate สำหรับ order_service entities
// WHY AutoMigrate แทน migration file ใน local dev?
//   - AutoMigrate สะดวกสำหรับ local dev (ไม่ต้อง run migration script)
//   - Production ควรใช้ migration tool (golang-migrate) สำหรับ version control ของ schema
//   - migrations/ folder มี SQL files สำหรับ production deploy
func OpenDatabase(dsn string) *gorm.DB {
	db, err := database.ConnectPostgres(dsn)
	if err != nil {
		panic("failed to connect to order database: " + err.Error())
	}

	err = db.AutoMigrate(
		&entity.OrderEntity{},
		&entity.OrderItemEntity{},
		&entity.OutboxEventEntity{},
		&entity.InboxEventEntity{},
		&entity.PaymentEntity{},
	)
	if err != nil {
		panic("failed to migrate order database: " + err.Error())
	}

	return db
}
