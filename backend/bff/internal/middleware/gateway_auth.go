package middleware

import (
	"jwtutils"
	"strings"

	"github.com/gofiber/fiber/v2"
)

// GatewayAuth ทำหน้าที่เป็น centralized auth สำหรับทุก request ที่ผ่าน BFF
//   - Public routes: ปล่อยผ่านเลย
//   - Protected routes: ต้องมี valid JWT (access token)
//   - Admin routes: ต้องมี valid JWT + role=admin
//   - Customer routes (ตะกร้า, order): ต้องไม่ใช่ admin
func GatewayAuth(jwtService *jwtutils.JWTService) fiber.Handler {
	return func(c *fiber.Ctx) error {
		path := c.Path()
		method := c.Method()

		// ─── Public routes → ไม่ต้องมี Token ───
		if isPublicRoute(path, method) {
			return c.Next()
		}

		// ─── ดึง Authorization header ───
		authHeader := c.Get("Authorization")
		if authHeader == "" {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error": "Missing authorization header",
			})
		}

		tokenString := strings.TrimPrefix(authHeader, "Bearer ")
		if tokenString == authHeader {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error": "Invalid token format",
			})
		}

		// ─── Validate JWT ───
		claims, err := jwtService.ValidateToken(tokenString)
		if err != nil {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error": "Invalid or expired token",
			})
		}

		if claims.Type != jwtutils.AccessToken {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error": "Invalid token type",
			})
		}

		// Why ToLower: router ของ Fiber ไม่สนตัวพิมพ์เล็กใหญ่ /api/Cart จึงไปถึง cart service เหมือน /api/cart
		//              ถ้ากฎข้างล่างสนตัวพิมพ์ แค่พิมพ์ตัวใหญ่ก็อ้อมได้
		route := strings.ToLower(path)

		// ─── Admin routes → ต้อง role=admin ───
		if isAdminRoute(route) && claims.Role != "admin" {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"error": "Access denied: Admins only",
			})
		}

		// ─── Customer routes → ห้าม admin ───
		// Why: ลูกค้ากับ admin อยู่คนละตารางและนับเลขจาก 1 เหมือนกัน แต่ service ข้างในเห็นแค่ X-User-ID
		//      ถ้าปล่อยผ่าน admin เลข 1 จะได้ตะกร้าและ order ของลูกค้าเลข 1
		if isCustomerRoute(route) && claims.Role == "admin" {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"error": "Access denied: Customers only",
			})
		}

		// ─── ฝัง user info ใน Locals สำหรับ proxy forward ───
		c.Locals("user_id", claims.UserID)
		c.Locals("role", claims.Role)

		return c.Next()
	}
}

// isPublicRoute ตรวจสอบว่า route นี้เป็น public หรือไม่
func isPublicRoute(path, method string) bool {
	// Auth: login, logout, refresh-token, google — เป็น public เพราะยังไม่มี token
	// Why: /api/auth/auth/me ต้องการ JWT — ยกเว้นออกจาก public rule
	//      ถ้าปล่อยผ่านโดยไม่ validate JWT → BFF ไม่ set X-User-ID/X-Role headers
	//      → InternalAuthMiddleware ใน auth-service ไม่เจอ X-User-ID → 401 ทุกครั้ง
	if strings.HasPrefix(path, "/api/auth/auth/") && path != "/api/auth/auth/me" {
		return true
	}
	// Auth: user register
	if path == "/api/auth/users/register" && method == "POST" {
		return true
	}
	// Auth: admin register (ใช้ X-Admin-Secret แยก — ไม่ใช่ JWT)
	if path == "/api/auth/admin/register" && method == "POST" {
		return true
	}

	// AI Chat
	if path == "/chat" {
		return true
	}

	// Stripe Webhook — ใช้ HMAC signature ไม่ใช่ JWT
	// Stripe เรียก endpoint นี้โดยตรง ไม่มี Authorization header
	if path == "/webhook/payment" && method == "POST" {
		return true
	}

	// Catalog: ทุก route เป็น public (read-only search)
	if strings.HasPrefix(path, "/api/catalog") {
		return true
	}

	// Products, Categories, Attributes: GET ที่ไม่ใช่ admin path
	if method == "GET" {
		if strings.HasPrefix(path, "/api/products") && !strings.Contains(path, "/admin") {
			return true
		}
		if strings.HasPrefix(path, "/api/categories") && !strings.Contains(path, "/admin") {
			return true
		}
		if strings.HasPrefix(path, "/api/attributes") && !strings.Contains(path, "/admin") {
			return true
		}
	}

	return false
}

// isCustomerRoute ตรวจสอบว่า route นี้เป็นของส่วนตัวของลูกค้า (ระบุตัวด้วย X-User-ID) หรือไม่
// Why ไม่รวม /api/auth/users: ที่นั่นระบุลูกค้าด้วย id ใน URL ไม่ใช่ X-User-ID และตั้งใจให้ admin เข้าได้
func isCustomerRoute(path string) bool {
	if isAdminRoute(path) {
		return false
	}
	customerPrefixes := []string{
		"/api/cart",
		"/api/orders",
		"/api/order-history",
	}
	for _, prefix := range customerPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// isAdminRoute ตรวจสอบว่า route นี้ต้องการสิทธิ์ admin หรือไม่
func isAdminRoute(path string) bool {
	adminPrefixes := []string{
		"/api/products/admin",
		"/api/categories/admin",
		"/api/attributes/admin",
		"/api/orders/admin",
		"/api/order-history/admin",
	}
	for _, prefix := range adminPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}
