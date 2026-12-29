package main

import (
	"auth_service/internal/adapter/handler/http"
	repository "auth_service/internal/adapter/repository/postgres"
	"authmiddleware"
	"crypto/subtle"
	"health"
	"jwtutils"
	"logs"
	"os"

	"auth_service/internal/config"
	"auth_service/internal/core/service"

	"github.com/gofiber/fiber/v2"
	"github.com/joho/godotenv"
)

// What: Composition Root — จุดเดียวที่ wiring dependency ทั้งหมดเข้าด้วยกัน
// Why:  ทำให้ inner layers (domain, service) ไม่รู้จัก framework ใด ๆ
//
//	และง่ายต่อการ swap implementation ในอนาคต (เช่น เปลี่ยน DB หรือ HTTP framework)
func main() {
	// What: โหลด config จาก environment variable แล้วเปิด connection ไปยัง Postgres
	cfg := config.LoadConfig()
	dsn := cfg.GetDSN()
	db := config.OpenDatabase(dsn)

	// What: สร้าง Repository instances — ชั้นที่คุยกับ DB โดยตรง
	// Why:  แยก Repository ออกเป็น interface ทำให้ service layer test ได้โดยไม่ต้องใช้ DB จริง
	userRepository := repository.NewUserRepository(db)
	adminRepository := repository.NewAdminRepository(db)
	sessionRepository := repository.NewSessionRepository(db)

	// What: โหลด JWT_SECRET จาก env เพื่อใช้ sign/verify token
	_ = godotenv.Load()
	// Why:  ไม่มี fallback — ค่าตายตัวในโค้ดทำให้ใครอ่าน repo ก็ปลอม token ได้ จึงหยุด service ตั้งแต่ start
	value := os.Getenv("JWT_SECRET")
	if value == "" {
		panic("JWT_SECRET is required")
	}

	// What: อ่าน ADMIN_SECRET_KEY ครั้งเดียวตอน start
	// Why:  ถ้ามี fallback ตายตัว ใครอ่าน repo ก็สร้าง admin เองได้
	expectedSecret := os.Getenv("ADMIN_SECRET_KEY")
	if expectedSecret == "" {
		panic("ADMIN_SECRET_KEY is required")
	}

	// What: inline middleware สำหรับป้องกัน endpoint สร้าง Admin
	// Why:  Admin ไม่ควรสมัครเองได้ — ต้องรู้ secret key ของระบบก่อน
	// TODO: ย้าย adminSecretGuard ออกไปอยู่ใน pkg/middleware เพื่อ reuse ข้าม service
	adminSecretGuard := func(c *fiber.Ctx) error {
		// What: ดึง secret จาก request header แล้วเปรียบเทียบกับค่าที่ระบบกำหนด
		// Why:  ใช้ ConstantTimeCompare แทน != เพราะ != หยุดทันทีที่เจอ byte แรกที่ไม่ตรง
		//       คนยิง request ซ้ำๆ จับเวลาตอบได้ว่าเดาถูกไปกี่ byte แล้ว → เดา secret ทีละ byte ได้
		//       ส่วน ConstantTimeCompare ใช้เวลาเท่ากันไม่ว่าจะผิดที่ byte ไหน (ความยาวยังรั่วได้ แต่ไม่พอให้เดาเนื้อหา)
		//       header ว่างถูกปฏิเสธเสมอ: expectedSecret ห้ามว่างตั้งแต่ start ความยาวจึงไม่มีทางตรงกัน
		clientSecret := c.Get("X-Admin-Secret")
		if clientSecret == "" || subtle.ConstantTimeCompare([]byte(clientSecret), []byte(expectedSecret)) != 1 {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error": "Unauthorized: Invalid admin secret key",
			})
		}
		return c.Next()
	}

	// What: JWTService ใช้สำหรับ generate และ validate token ทั้ง access และ refresh
	jwtService := jwtutils.NewJWTService(value, "ecommerce_app")
	// Why: log fingerprint แทนตัว secret — เทียบกับ log ของ bff ได้ว่าใช้ secret ตรงกันไหม
	logs.Info("JWT_SECRET fingerprint: " + jwtService.SecretFingerprint() + " (must match bff)")

	// What: สร้าง Service instances — ชั้น Business Logic
	userService := service.NewUserService(userRepository)
	adminService := service.NewAdminService(adminRepository)
	// Why: authService ต้องรู้จักทั้ง userRepo, adminRepo, sessionRepo
	//      เพราะ login ได้สองแบบ (user / admin) และต้องจัดการ session เอง
	authservice := service.NewAuthService(userRepository, adminRepository, sessionRepository, jwtService, cfg.GoogleClientID)

	// What: สร้าง Handler instances — ชั้น HTTP Adapter รับ/ส่ง request
	userHandler := http.NewUserHandler(userService)
	adminHandler := http.NewAdminHandler(adminService)
	authHandler := http.NewAuthHandler(userService, adminService, authservice, cfg.CookieSecure)

	// What: สร้าง JWT middleware สำหรับตรวจสอบ access token ใน header
	// Why:  BFF ทำ JWT validation แล้ว — service แค่อ่าน X-User-ID/X-Role จาก headers
	internalAuth := authmiddleware.InternalAuthMiddleware()

	sqlDB, err := db.DB()
	if err != nil {
		panic("failed to get sql.DB from gorm: " + err.Error())
	}
	defer sqlDB.Close() //nolint:errcheck

	// What: สร้าง Fiber app instance
	app := fiber.New(health.ServerConfig(fiber.Config{}))
	app.Use(health.Recover("auth")) // ต้องเป็นตัวแรก: panic ใน handler → 500 แทน service ดับ

	// What: /healthz + /readyz สำหรับ docker healthcheck — ต้องมาก่อน route ที่มี guard
	checker := health.New("auth").Add("postgres", health.SQL(sqlDB))
	checker.Register(app)

	// --- Public Routes (ไม่ต้อง login) ---

	// What: endpoint สมัครสมาชิก user ทั่วไป ไม่ต้องมี token
	app.Post("/users/register", userHandler.RegisterUser)

	// What: endpoint สร้าง admin ต้องมี ADMIN_SECRET_KEY ใน header ก่อน
	app.Post("/admin/register", adminSecretGuard, adminHandler.RegisterAdmin)

	// --- Auth Routes ---
	authGroup := app.Group("/auth")
	// What: login แล้วรับ access_token + refresh_token กลับมา
	authGroup.Post("/user-login", authHandler.LoginUser)
	authGroup.Post("/admin-login", authHandler.LoginAdmin)
	// What: revoke refresh token ทำให้ session หมดอายุทันที
	authGroup.Post("/logout", authHandler.Logout)
	// What: แลก refresh_token เก่า → ได้ access_token ใหม่
	authGroup.Post("/refresh-token", authHandler.RefreshToken)
	// What: Google OAuth — รับ Google ID token แล้ว find-or-create user + ออก JWT
	authGroup.Post("/google", authHandler.GoogleLogin)
	// What: unified /auth/me — ทำงานได้กับทั้ง user และ admin token
	// Why:  /users/me ดึงจาก user table เท่านั้น admin token หา user ไม่เจอ (404)
	authGroup.Get("/me", internalAuth, authHandler.GetMe)

	// --- Protected Routes (ต้องมี valid access_token) ---
	// Why: ใช้ Group + Middleware เพื่อให้ทุก route ในกลุ่มถูก intercept โดย authMiddleware
	protected := app.Group("/users", internalAuth)

	protected.Post("/update/:id", userHandler.UpdateProfile)
	protected.Post("/chgpass/:id", userHandler.ChangePassword)

	// Why: ต้องประกาศ /me ก่อน /:id เสมอ — Fiber จับ route แบบ first-match
	//      ถ้าประกาศ /:id ก่อน คำว่า "me" จะถูกดักเป็น param แทน
	//protected.Get("/me", userHandler.GetMyProfile)

	// What: ดึงโปรไฟล์ของ user ตาม ID (admin หรือเจ้าของเท่านั้น)
	protected.Get("/:id", userHandler.GetProfile)

	logs.Info("Auth service started at port 3001")

	// What: เริ่ม listen HTTP server ที่ port 3001 แล้วรอ SIGINT/SIGTERM เพื่อปิดแบบ graceful
	// Why:  docker stop / deploy ใหม่ จะไม่ตัด request login ที่กำลังทำงานอยู่กลางทาง
	if err := checker.Serve(app, ":3001"); err != nil {
		panic("failed to run server: " + err.Error())
	}
}
