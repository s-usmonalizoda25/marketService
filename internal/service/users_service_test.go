package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s-usmonalizoda25/marketService/internal/infrastructure/security"
	"github.com/s-usmonalizoda25/marketService/internal/models"
	"github.com/s-usmonalizoda25/marketService/pkg/cache"
	"github.com/s-usmonalizoda25/marketService/pkg/errs"
	"github.com/s-usmonalizoda25/marketService/pkg/logger"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

// fakeUserRepo — хранилище пользователей и токенов в памяти.
type fakeUserRepo struct {
	users  map[uint]*models.User
	tokens map[string]*models.RefreshToken
	nextID uint
}

func newFakeUserRepo() *fakeUserRepo {
	return &fakeUserRepo{users: map[uint]*models.User{}, tokens: map[string]*models.RefreshToken{}, nextID: 1}
}

func (r *fakeUserRepo) CreateUser(_ context.Context, req *models.RegisterRequest, hash string) (uint, error) {
	for _, u := range r.users {
		if u.Email == req.Email {
			return 0, errs.ErrEmailAlreadyExists
		}
	}
	id := r.nextID
	r.nextID++
	r.users[id] = &models.User{ID: id, Name: req.Name, Email: req.Email, Phone: req.Phone, PassworHash: hash, Role: models.RoleUser}
	return id, nil
}

func (r *fakeUserRepo) GetUserByEmail(_ context.Context, email string) (*models.User, error) {
	for _, u := range r.users {
		if u.Email == email && u.DeletedAT == nil {
			cp := *u
			return &cp, nil
		}
	}
	return nil, errs.ErrUserNotFound
}

func (r *fakeUserRepo) GetUserById(_ context.Context, id uint) (*models.User, error) {
	u, ok := r.users[id]
	if !ok || u.DeletedAT != nil {
		return nil, errs.ErrUserNotFound
	}
	cp := *u
	return &cp, nil
}

func (r *fakeUserRepo) SaveRefreshTokens(_ context.Context, userID uint, hash string, exp time.Time) error {
	r.tokens[hash] = &models.RefreshToken{Token: hash, UserID: userID, ExpiresAt: exp}
	return nil
}

func (r *fakeUserRepo) GetRefreshToken(_ context.Context, hash string) (*models.RefreshToken, error) {
	t, ok := r.tokens[hash]
	if !ok {
		return nil, errs.ErrTokenInvalid
	}
	return t, nil
}

func (r *fakeUserRepo) DeleteRefreshToken(_ context.Context, hash string) error {
	delete(r.tokens, hash)
	return nil
}

func (r *fakeUserRepo) UpdateUser(context.Context, uint, string, string) error { return nil }

func (r *fakeUserRepo) SoftDeleteUser(_ context.Context, id uint) error {
	now := time.Now()
	r.users[id].DeletedAT = &now
	return nil
}

func (r *fakeUserRepo) GetAllUsers(context.Context) ([]models.User, error) { return nil, nil }
func (r *fakeUserRepo) UpdateUserRole(context.Context, uint, models.UserRole) error {
	return nil
}
func (r *fakeUserRepo) UpdatePassword(context.Context, uint, string) error { return nil }
func (r *fakeUserRepo) SaveLoginHistory(context.Context, uint, string, string) error {
	return errors.New("history table is down") // вход всё равно должен пройти
}
func (r *fakeUserRepo) GetLoginHistory(context.Context, uint, bool) ([]models.LoginHistory, error) {
	return nil, nil
}

// fakeMailer запоминает последний отправленный код.
type fakeMailer struct {
	sent int
	code string
}

func (m *fakeMailer) SendOTP(_ context.Context, _ string, code string) error {
	m.sent++
	m.code = code
	return nil
}

func newUserService() (*MyUserService, *fakeUserRepo, *fakeMailer, cache.MemoryCache) {
	repo, mailer, c := newFakeUserRepo(), &fakeMailer{}, cache.NewMemoryCache()
	svc := NewMyUserService(
		repo,
		security.NewBcryptHasher(bcrypt.MinCost),
		security.NewJWTManager("test-secret", time.Minute),
		c,
		mailer,
		&logger.Logger{Logger: zap.NewNop()},
	)
	return svc, repo, mailer, c
}

var regReq = models.RegisterReq{Name: "Ali", Email: "ali@example.com", Password: "secret123", Phone: "+992900000000"}

func TestRegister_ResendIsRateLimited(t *testing.T) {
	svc, _, mailer, _ := newUserService()

	if err := svc.RegisterRequest(regReq); err != nil {
		t.Fatalf("first request failed: %v", err)
	}
	// Регрессия: из-за опечатки в ключе ограничение не срабатывало.
	if err := svc.RegisterRequest(regReq); !errors.Is(err, errs.ErrTooManyRequests) {
		t.Fatalf("second request: want ErrTooManyRequests, got %v", err)
	}
	if mailer.sent != 1 {
		t.Fatalf("OTP must be sent once, sent %d times", mailer.sent)
	}
}

func TestRegister_PasswordIsNotKeptInPlainText(t *testing.T) {
	svc, _, _, c := newUserService()
	_ = svc.RegisterRequest(regReq)

	val, _ := c.Get(regReq.Email)
	waiting := val.(models.WaitingUser)
	if waiting.PasswordHash == regReq.Password || waiting.PasswordHash == "" {
		t.Fatal("password must be hashed before it is cached")
	}
}

func TestVerifyEmail(t *testing.T) {
	svc, repo, mailer, _ := newUserService()
	_ = svc.RegisterRequest(regReq)

	if _, err := svc.VerifyEmail(context.Background(), models.VerifyReq{Email: regReq.Email, Code: "000000x"}); !errors.Is(err, errs.ErrInvalidOtp) {
		t.Fatalf("wrong code: want ErrInvalidOtp, got %v", err)
	}

	id, err := svc.VerifyEmail(context.Background(), models.VerifyReq{Email: regReq.Email, Code: mailer.code})
	if err != nil {
		t.Fatalf("right code rejected: %v", err)
	}
	if err := security.NewBcryptHasher(bcrypt.MinCost).Compare(repo.users[id].PassworHash, regReq.Password); err != nil {
		t.Fatal("stored hash does not match the password")
	}
}

func TestVerifyEmail_TooManyAttempts(t *testing.T) {
	svc, _, _, _ := newUserService()
	_ = svc.RegisterRequest(regReq)

	var err error
	for i := 0; i < maxOtpAttempts; i++ {
		_, err = svc.VerifyEmail(context.Background(), models.VerifyReq{Email: regReq.Email, Code: "wrong"})
	}
	if !errors.Is(err, errs.ErrTooManyAttempts) {
		t.Fatalf("want ErrTooManyAttempts, got %v", err)
	}
}

func registered(t *testing.T) (*MyUserService, *fakeUserRepo) {
	t.Helper()
	svc, repo, mailer, _ := newUserService()
	_ = svc.RegisterRequest(regReq)
	if _, err := svc.VerifyEmail(context.Background(), models.VerifyReq{Email: regReq.Email, Code: mailer.code}); err != nil {
		t.Fatal(err)
	}
	return svc, repo
}

func TestLogin_SameErrorForUnknownEmailAndWrongPassword(t *testing.T) {
	svc, _ := registered(t)
	ctx := context.Background()

	if _, err := svc.Login(ctx, &models.LoginRequest{Email: regReq.Email, Password: regReq.Password}, "1.2.3.4", "test"); err != nil {
		t.Fatalf("valid login failed (history errors must not break login): %v", err)
	}
	if _, err := svc.Login(ctx, &models.LoginRequest{Email: regReq.Email, Password: "wrong"}, "", ""); !errors.Is(err, errs.ErrInvalidCredentials) {
		t.Fatalf("wrong password: got %v", err)
	}
	if _, err := svc.Login(ctx, &models.LoginRequest{Email: "nobody@example.com", Password: "x"}, "", ""); !errors.Is(err, errs.ErrInvalidCredentials) {
		t.Fatalf("unknown email must look like wrong password, got %v", err)
	}
}

func TestRefresh_RotatesToken(t *testing.T) {
	svc, _ := registered(t)
	ctx := context.Background()
	res, _ := svc.Login(ctx, &models.LoginRequest{Email: regReq.Email, Password: regReq.Password}, "", "")

	next, err := svc.Refresh(ctx, res.RefreshToken)
	if err != nil {
		t.Fatalf("refresh failed: %v", err)
	}
	if next.RefreshToken == res.RefreshToken {
		t.Fatal("refresh token must be rotated")
	}
	if _, err := svc.Refresh(ctx, res.RefreshToken); !errors.Is(err, errs.ErrTokenInvalid) {
		t.Fatalf("old refresh token must not work again, got %v", err)
	}
}

func TestRefresh_DeletedUser(t *testing.T) {
	svc, repo := registered(t)
	ctx := context.Background()
	res, _ := svc.Login(ctx, &models.LoginRequest{Email: regReq.Email, Password: regReq.Password}, "", "")

	_ = repo.SoftDeleteUser(ctx, 1)
	if _, err := svc.Refresh(ctx, res.RefreshToken); !errors.Is(err, errs.ErrTokenInvalid) {
		t.Fatalf("deleted user must not refresh, got %v", err)
	}
}

func TestLogout_OnlyOwnToken(t *testing.T) {
	svc, _ := registered(t)
	ctx := context.Background()
	res, _ := svc.Login(ctx, &models.LoginRequest{Email: regReq.Email, Password: regReq.Password}, "", "")

	if err := svc.Logout(ctx, 999, res.RefreshToken); !errors.Is(err, errs.ErrTokenInvalid) {
		t.Fatalf("someone else's token: want ErrTokenInvalid, got %v", err)
	}
	if err := svc.Logout(ctx, 1, res.RefreshToken); err != nil {
		t.Fatalf("own logout failed: %v", err)
	}
	if _, err := svc.Refresh(ctx, res.RefreshToken); err == nil {
		t.Fatal("token must be revoked after logout")
	}
}
