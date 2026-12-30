package service

import (
	"auth_service/internal/core/domain"
	repo "auth_service/internal/core/port/repo"
	service "auth_service/internal/core/port/service"
	dto "auth_service/internal/core/port/service/dto"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"errs"
	"jwtutils"
	"logs"
	"time"

	"google.golang.org/api/idtoken"
)

// What: authService จัดการ login, logout และ token rotation
// Why:  แยก auth logic ออกจาก user/admin service เพราะมัน cross-cutting
//
//	(ทั้ง user และ admin login ผ่านที่เดียวกัน)
type authService struct {
	userRepo       repo.UserRepository
	adminRepo      repo.AdminRepository
	sessionRepo    repo.SessionRepository
	jwtService     *jwtutils.JWTService
	googleClientID string
	// Why: แยกเป็นช่องเพื่อให้เทสต์ใส่ตัวปลอมได้ ของจริงต้องถามกุญแจจาก Google
	validateGoogle func(ctx context.Context, idToken, audience string) (*idtoken.Payload, error)
}

// What: constructor — inject dependencies ทั้งหมดที่ auth service ต้องการ
func NewAuthService(userRepo repo.UserRepository, adminRepo repo.AdminRepository, sessionRepo repo.SessionRepository, jwtService *jwtutils.JWTService, googleClientID string) service.AuthService {
	return &authService{
		userRepo:       userRepo,
		adminRepo:      adminRepo,
		sessionRepo:    sessionRepo,
		jwtService:     jwtService,
		googleClientID: googleClientID,
		validateGoogle: idtoken.Validate,
	}
}

// invalidCredentials คือคำตอบเดียวของ login ที่ไม่ผ่าน ทั้งไม่มีบัญชีและรหัสผิด
// WHY? ถ้าสองกรณีตอบต่างกัน ลองไล่อีเมลไปเรื่อยๆ ก็รู้ว่าใครเป็นลูกค้าของร้าน
//
//	สาเหตุจริงดูได้จาก log
const invalidCredentials = "invalid credentials"

// What: login flow สำหรับ user
//  1. หา user จาก email
//  2. ตรวจสอบ password
//  3. ออก access token + refresh token
//  4. บันทึก session ลง DB
//
// Why:  session ต้องบันทึกเพื่อให้ logout / revoke token ได้ทันที
func (s *authService) LoginUser(ctx context.Context, email, password, ipAddress, deviceInfo string) (*dto.LoginResponse, error) {
	// What: ค้นหา user ด้วย email — ไม่เจอต้องตอบเหมือนรหัสผิดทุกอย่าง ทั้งข้อความและเวลาที่ใช้
	user, err := s.userRepo.FindByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, domain.ErrUserNotFound) {
			logs.Error(err)
			domain.CompareMissingAccount(password)
			return nil, errs.NewUnauthorizedError(invalidCredentials)
		}
		logs.Error(err)
		return nil, errs.NewUnexpectedError()
	}

	// What: ตรวจสอบ password กับ bcrypt hash ที่เก็บไว้
	err = user.CheckPassword(password)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewUnauthorizedError(invalidCredentials)
	}

	// What: ออก short-lived access token (เช่น 15 นาที)
	// Why: ใช้ user.Role จาก DB ไม่ hardcode — ถ้าเพิ่ม role ใหม่ใน user table (staff, vip)
	//      token จะสะท้อนค่าจริงทันทีโดยไม่ต้องแก้โค้ดตรงนี้อีก
	//      ค่าไม่เคยว่างเพราะ UserEntity มี `default:'customer';not null` และ repo sync กลับมาให้
	accessToken, err := s.jwtService.GenerateToken(user.ID, user.Role, jwtutils.AccessToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("access generate token error")
	}

	// What: ออก long-lived refresh token (7 วัน) ใช้ขอ access token ใหม่
	refreshToken, err := s.jwtService.GenerateToken(user.ID, user.Role, jwtutils.RefreshToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("refresh generate token error")
	}

	// What: บันทึก session ลง DB พร้อม metadata (IP, device, expiry)
	// Why:  เก็บ session ไว้เพื่อ validate และ revoke token ได้ในภายหลัง
	session := &domain.Session{
		UserID:       &user.ID,
		AdminID:      nil,
		RefreshToken: refreshToken,
		DeviceInfo:   deviceInfo,
		IPAddress:    ipAddress,
		// Why: ExpiredAt ต้องตรงกับ JWT expiry ของ refresh token
		// TODO: ดึงค่า expiry จาก jwtService แทนการ hardcode 7 วัน เพื่อให้ sync กันเสมอ
		ExpiredAt: time.Now().Add(7 * 24 * time.Hour),
		IsRevoked: false,
	}

	if err = s.sessionRepo.CreatePasswordSession(ctx, session, user.Password.String()); err != nil {
		logs.Error(err)
		// Why: รหัสที่เพิ่งตรวจผ่านถูกเปลี่ยนไปแล้วระหว่างทาง = ตอนนี้เป็นรหัสผิด
		if errors.Is(err, domain.ErrCredentialsChanged) {
			return nil, errs.NewUnauthorizedError(invalidCredentials)
		}
		return nil, errs.NewUnexpectedError()
	}

	return &dto.LoginResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	}, nil
}

// What: login flow สำหรับ admin — เหมือน LoginUser แต่ใช้ username แทน email
// Why:  admin เป็น internal account ไม่จำเป็นต้องมี email
func (s *authService) LoginAdmin(ctx context.Context, username, password, ipAddress, deviceInfo string) (*dto.LoginResponse, error) {
	// What: FindByUserName คืน nil (ไม่ใช่ error) ถ้าไม่เจอ — ต้องเช็ค nil แยก
	admin, err := s.adminRepo.FindByUsername(ctx, username)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewUnexpectedError()
	}

	// Why: แยก "ไม่เจอ" กับ "DB error" ออกจากกัน เพื่อ response ที่ถูกต้อง
	if admin == nil {
		logs.Error("admin login: username not found")
		domain.CompareMissingAccount(password)
		return nil, errs.NewUnauthorizedError(invalidCredentials)
	}

	err = admin.CheckPassword(password)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewUnauthorizedError(invalidCredentials)
	}

	// What: ออก token ด้วย role "admin" เพื่อให้ middleware แยกสิทธิ์ได้
	accessToken, err := s.jwtService.GenerateToken(admin.ID, "admin", jwtutils.AccessToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("access generate token error")
	}

	refreshToken, err := s.jwtService.GenerateToken(admin.ID, "admin", jwtutils.RefreshToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("refresh generate token error")
	}

	session := &domain.Session{
		AdminID:      &admin.ID,
		UserID:       nil,
		RefreshToken: refreshToken,
		DeviceInfo:   deviceInfo,
		IPAddress:    ipAddress,
		ExpiredAt:    time.Now().Add(7 * 24 * time.Hour),
		IsRevoked:    false,
	}

	if err = s.sessionRepo.CreateSession(ctx, session); err != nil {
		logs.Error(err)
		return nil, err
	}

	return &dto.LoginResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	}, nil
}

// What: revoke session ที่ตรงกับ refresh token ที่ส่งมา
// Why:  การ revoke ทำที่ DB เพราะ JWT ไม่มีวิธี invalidate ก่อนหมดอายุ
func (s *authService) Logout(ctx context.Context, refreshToken string) error {
	// What: ค้นหา session ก่อน เพื่อตรวจสอบสถานะปัจจุบัน
	session, err := s.sessionRepo.GetByRefreshToken(ctx, refreshToken)
	if err != nil {
		logs.Error(err)
		return errs.NewNotFoundError("session not found")
	}

	// What: ป้องกัน double-logout — token ที่ revoke แล้วไม่ต้อง revoke ซ้ำ
	if session.IsRevoked {
		return errs.NewValidationError("token is already revoked")
	}

	// What: mark session ว่า revoked แล้ว (soft invalidation)
	if err := s.sessionRepo.RevokeSession(ctx, refreshToken); err != nil {
		logs.Error(err)
		return errs.NewUnexpectedError()
	}

	return nil
}

// What: ใช้ refresh token ที่ valid เพื่อออก access token ใหม่
// Why:  access token มีอายุสั้น — user ไม่ต้อง login ใหม่ทุกครั้งที่หมดอายุ
// TODO: พิจารณา refresh token rotation (ออก refresh ใหม่ + revoke อันเก่า)
//
//	ช่วยลด risk กรณี refresh token ถูก leak
func (s *authService) RefreshToken(ctx context.Context, refreshToken string) (*dto.LoginResponse, error) {
	// What: validate signature และ claims ของ JWT ก่อน
	claims, err := s.jwtService.ValidateToken(refreshToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("invalid refresh token signature")
	}

	// Why: ป้องกัน panic ถ้า ValidateToken คืน nil claims (defensive check)
	if claims == nil {
		return nil, errs.NewValidationError("invalid token claims")
	}

	// What: ป้องกันการใช้ access token มา refresh (ต้องเป็น refresh token เท่านั้น)
	if claims.Type != jwtutils.RefreshToken {
		return nil, errs.NewNotFoundError("invalid token type")
	}

	// What: ตรวจสอบว่า session ยังอยู่ใน DB และยังไม่ถูก revoke
	session, err := s.sessionRepo.GetByRefreshToken(ctx, refreshToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewUnexpectedError()
	}

	// What: ถ้า session ถูก revoke แล้ว (logout ก่อนหน้า) ให้ปฏิเสธ
	if session.IsRevoked {
		return nil, errs.NewNotFoundError("token has been revoked")
	}

	// What: ตรวจสอบ expiry จาก DB (ไม่ใช่แค่ JWT) — ป้องกัน edge case
	if time.Now().After(session.ExpiredAt) {
		return nil, errs.NewValidationError("refresh token expired")
	}

	// What: หา subject ID จาก session record
	// Why:  ต้องดึงจาก DB ไม่ใช่ JWT เพราะต้องการ verify ว่า session ยังถูกต้อง
	var subjectID uint
	if session.UserID != nil {
		// What: session เป็นของ user
		subjectID = *session.UserID
	} else if session.AdminID != nil {
		// What: session เป็นของ admin
		subjectID = *session.AdminID
	} else {
		// What: ข้อมูล session ใน DB ผิดปกติ (ไม่มีทั้ง UserID และ AdminID)
		return nil, errs.NewUnexpectedError()
	}

	// What: ออก access token ใหม่ โดยคง role เดิมจาก claims
	newAccessToken, err := s.jwtService.GenerateToken(subjectID, claims.Role, jwtutils.AccessToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("access generate token error")
	}

	// What: คืน access token ใหม่ + refresh token เดิม (ไม่ rotate)
	return &dto.LoginResponse{
		AccessToken:  newAccessToken,
		RefreshToken: refreshToken,
	}, nil
}

// What: Google OAuth login — verify Google ID token แล้ว find-or-create user
// Why:  ใช้ google.golang.org/api/idtoken แทน manual http.Get เพราะ:
//   - Cache public keys ไว้ใน memory → verify offline, เร็วกว่ามาก
//   - ตรวจ aud (client ID) และ exp อัตโนมัติตาม JWT spec
func (s *authService) GoogleLoginUser(ctx context.Context, idToken, ipAddress, deviceInfo string) (*dto.LoginResponse, error) {
	// What: ตรวจสอบ signature, exp, aud ด้วย library — caches JWKS อัตโนมัติ
	// Why:  ถ้า googleClientID ว่าง ("") library จะ skip aud check
	//       → config.LoadConfig บังคับให้ตั้ง GOOGLE_CLIENT_ID ไม่งั้น service ไม่ start
	payload, err := s.validateGoogle(ctx, idToken, s.googleClientID)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewUnauthorizedError("invalid Google ID token")
	}

	// What: ดึงข้อมูล user จาก verified claims
	email, _ := payload.Claims["email"].(string)
	emailVerified, _ := payload.Claims["email_verified"].(bool)
	givenName, _ := payload.Claims["given_name"].(string)
	familyName, _ := payload.Claims["family_name"].(string)
	name, _ := payload.Claims["name"].(string)

	if !emailVerified {
		return nil, errs.NewValidationError("Google email is not verified")
	}

	if email == "" {
		return nil, errs.NewValidationError("could not retrieve email from Google token")
	}

	passwordReset := false
	// What: ค้นหา user ด้วย email — ถ้าไม่มีให้สร้างใหม่ (find-or-create)
	user, err := s.userRepo.FindByEmail(ctx, email)
	if err != nil {
		if !errors.Is(err, domain.ErrUserNotFound) {
			logs.Error(err)
			return nil, errs.NewUnexpectedError()
		}

		firstName := givenName
		if firstName == "" {
			firstName = name
		}

		newUser := &domain.User{
			FirstName: firstName,
			LastName:  familyName,
			Email:     email,
			Phone:     "",
			Address:   "",
			// Why: Google ยืนยันแล้วว่าเป็นเจ้าของอีเมลนี้ (เช็ค emailVerified ข้างบน)
			EmailVerified: true,
		}

		// What: ตั้ง Random Password ที่คาดเดาไม่ได้ (True Random)
		// Why: ปลอดภัยกว่าการเอา Sub มาต่อ String เพราะหากมีช่องโหว่ให้ Login ด้วย Email ปกติ แฮกเกอร์ก็เดารหัสผ่านนี้ไม่ได้
		if err := setRandomPassword(newUser); err != nil {
			logs.Error(err)
			return nil, errs.NewUnexpectedError()
		}

		if err := s.userRepo.CreateUser(ctx, newUser); err != nil {
			logs.Error(err)
			return nil, errs.NewUnexpectedError()
		}
		user = newUser
	} else if !user.EmailVerified {
		// What: บัญชีนี้มีคนสมัครด้วยรหัสผ่านไว้ก่อน และเพิ่งมีเจ้าของอีเมลตัวจริงมายืนยันเป็นครั้งแรก
		//       → ทิ้งรหัสเดิมและยกเลิกทุก session
		// Why:  หน้าสมัครไม่ได้ตรวจว่าเป็นเจ้าของอีเมลจริง คนสมัครอาจเป็นคนอื่นที่พิมพ์อีเมลนี้มา
		//       ถ้าปล่อยรหัสเดิมไว้ คนนั้นจะเข้าบัญชีของเจ้าของตัวจริงได้ตลอด
		// Note: access token ที่ออกไปแล้วยกเลิกไม่ได้ ใช้ได้จนครบ 15 นาที
		if err := setRandomPassword(user); err != nil {
			logs.Error(err)
			return nil, errs.NewUnexpectedError()
		}
		passwordReset, err = s.userRepo.ConfirmEmailOwner(ctx, user.ID, user.Password.String())
		if err != nil {
			logs.Error(err)
			return nil, errs.NewUnexpectedError()
		}
	}

	// What: ออก JWT tokens เหมือน login ปกติ — ใช้ user.Role จาก DB ไม่ hardcode
	// Note: กรณี find-or-create ค่า Role มาจาก userRepo.CreateUser ที่ sync กลับจาก entity
	accessToken, err := s.jwtService.GenerateToken(user.ID, user.Role, jwtutils.AccessToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("access generate token error")
	}

	refreshToken, err := s.jwtService.GenerateToken(user.ID, user.Role, jwtutils.RefreshToken)
	if err != nil {
		logs.Error(err)
		return nil, errs.NewValidationError("refresh generate token error")
	}

	session := &domain.Session{
		UserID:       &user.ID,
		AdminID:      nil,
		RefreshToken: refreshToken,
		DeviceInfo:   deviceInfo,
		IPAddress:    ipAddress,
		ExpiredAt:    time.Now().Add(7 * 24 * time.Hour),
		IsRevoked:    false,
	}

	if err = s.sessionRepo.CreateSession(ctx, session); err != nil {
		logs.Error(err)
		return nil, err
	}

	return &dto.LoginResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,

		PasswordReset: passwordReset,
	}, nil
}

// What: ตั้งรหัสสุ่มที่ไม่มีใครรู้ บัญชีนี้จึงเข้าได้ทาง Google เท่านั้น
func setRandomPassword(user *domain.User) error {
	raw, err := generateSecureToken(32)
	if err != nil {
		return err
	}
	return user.SetPassword(raw)
}

// Helper function สำหรับสร้าง True Random String
func generateSecureToken(length int) (string, error) {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
