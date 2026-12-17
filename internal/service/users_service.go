package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/s-usmonalizoda25/marketService/internal/infrastructure/security"
	"github.com/s-usmonalizoda25/marketService/internal/models"
	"github.com/s-usmonalizoda25/marketService/internal/repository"
	"github.com/s-usmonalizoda25/marketService/pkg/cache"
	"github.com/s-usmonalizoda25/marketService/pkg/errs"
	"github.com/s-usmonalizoda25/marketService/pkg/logger"
	"go.uber.org/zap"
)

type UserService interface {
	Register(ctx context.Context, req *models.RegisterRequest) (uint, error)
	Login(ctx context.Context, req *models.LoginRequest, ip, userAgent string) (*models.TokenResponse, error)
	Refresh(ctx context.Context, refreshToken string) (*models.TokenResponse, error)
	GetProfile(ctx context.Context, id uint) (*models.User, error)
	UpdateProfile(ctx context.Context, id uint, req *models.UpdateProfileRequest) error
	DeleteMe(ctx context.Context, id uint) error
	GetAllUsers(ctx context.Context) ([]models.User, error)
	ChangeRole(ctx context.Context, id uint, role string) error
	RegisterRequest(req models.RegisterReq) error
	VerifyEmail(ctx context.Context, req models.VerifyReq) (uint, error)
	ChangePassword(ctx context.Context, id uint, oldPass, newPass string) error
	GetLoginHistory(ctx context.Context, userID uint, role string) ([]models.LoginHistory, error)
	Logout(ctx context.Context, userID uint, refreshToken string) error
}

const (
	// Префикс ключа ограничения частоты отправки OTP. Раньше проверялся ключ "linit:",
	// а записывался "limit:", из-за опечатки ограничение не работало вообще.
	otpLimitPrefix = "limit:"
	otpResendDelay = 2 * time.Minute
	otpTTL         = 10 * time.Minute
	maxOtpAttempts = 3

	// Один срок жизни refresh-токена и при входе, и при обновлении (было 30 и 7 дней).
	refreshTokenTTL = 30 * 24 * time.Hour
)

type MyUserService struct {
	repo       repository.UserRepo
	hasher     *security.BcryptHasher
	jwtManager *security.JWTManager
	cache      cache.MemoryCache
	mailer     EmailSender
	log        *logger.Logger
}

type EmailSender interface {
	SendOTP(ctx context.Context, email string, code string) error
}

func NewMyUserService(repo repository.UserRepo, hasher *security.BcryptHasher, jwtManager *security.JWTManager, cache cache.MemoryCache, mailer EmailSender, log *logger.Logger) *MyUserService {
	return &MyUserService{
		repo:       repo,
		hasher:     hasher,
		jwtManager: jwtManager,
		cache:      cache,
		mailer:     mailer,
		log:        log,
	}
}

func (s *MyUserService) RegisterRequest(req models.RegisterReq) error {
	if _, found := s.cache.Get(otpLimitPrefix + req.Email); found {
		return errs.ErrTooManyRequests
	}
	otp, err := security.GenerateOTP()
	if err != nil {
		return err
	}

	// Пароль хешируем сразу: открытый пароль не должен лежать в памяти 10 минут,
	// пока пользователь вводит код.
	passwordHash, err := s.hasher.Hash(req.Password)
	if err != nil {
		return err
	}

	if err := s.mailer.SendOTP(context.Background(), req.Email, otp); err != nil {
		return err
	}

	s.cache.Set(otpLimitPrefix+req.Email, true, otpResendDelay)

	waitingUser := models.WaitingUser{
		User: models.User{
			Name:  req.Name,
			Email: req.Email,
			Phone: req.Phone,
		},
		PasswordHash: passwordHash,
		Otp:          otp,
		CreatedAt:    time.Now(),
	}

	s.cache.Set(req.Email, waitingUser, otpTTL)
	return nil
}

func (s *MyUserService) VerifyEmail(ctx context.Context, req models.VerifyReq) (uint, error) {
	val, found := s.cache.Get(req.Email)
	if !found {
		return 0, errs.ErrInvalidOtp
	}

	inwaiting, ok := val.(models.WaitingUser)
	if !ok {
		return 0, errs.ErrInvalidOtp
	}

	if time.Since(inwaiting.CreatedAt) > otpTTL {
		s.cache.Remove(req.Email)
		return 0, errs.ErrOtpExpired
	}

	// Сравнение за постоянное время: по скорости ответа нельзя подобрать код по цифре.
	if subtle.ConstantTimeCompare([]byte(inwaiting.Otp), []byte(req.Code)) != 1 {
		inwaiting.Attempts++
		if inwaiting.Attempts >= maxOtpAttempts {
			s.cache.Remove(req.Email)
			return 0, errs.ErrTooManyAttempts
		}
		s.cache.Set(req.Email, inwaiting, otpTTL-time.Since(inwaiting.CreatedAt))
		return 0, errs.ErrInvalidOtp
	}

	id, err := s.repo.CreateUser(ctx, &models.RegisterRequest{
		Name:  inwaiting.User.Name,
		Email: inwaiting.User.Email,
		Phone: inwaiting.User.Phone,
	}, inwaiting.PasswordHash)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return 0, errs.ErrEmailAlreadyExists
		}
		return 0, err
	}

	s.cache.Remove(req.Email)
	return id, nil
}

func (s *MyUserService) Register(ctx context.Context, req *models.RegisterRequest) (uint, error) {
	passwordHash, err := s.hasher.Hash(req.Password)
	if err != nil {
		return 0, err
	}

	id, err := s.repo.CreateUser(ctx, req, passwordHash)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return 0, errs.ErrEmailAlreadyExists
		}
		return 0, err
	}

	return id, nil
}

func (s *MyUserService) Login(ctx context.Context, req *models.LoginRequest, ip, userAgent string) (*models.TokenResponse, error) {
	user, err := s.repo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		// Тот же ответ, что и на неверный пароль: иначе по 404/401 можно узнать,
		// какие email зарегистрированы.
		if errors.Is(err, errs.ErrUserNotFound) {
			return nil, errs.ErrInvalidCredentials
		}
		return nil, err
	}

	err = s.hasher.Compare(user.PassworHash, req.Password)
	if err != nil {
		return nil, errs.ErrInvalidCredentials
	}

	accessToken, expiresAt, err := s.jwtManager.GenerateAccessToken(user.ID, string(user.Role))
	if err != nil {
		return nil, err
	}

	refreshToken, err := s.jwtManager.GenerateRefreshToken()
	if err != nil {
		return nil, err
	}

	refreshExpiresAt := time.Now().Add(refreshTokenTTL)

	tokenHash := security.HashToken(refreshToken)
	err = s.repo.SaveRefreshTokens(ctx, user.ID, tokenHash, refreshExpiresAt)
	if err != nil {
		return nil, err
	}

	err = s.repo.SaveLoginHistory(ctx, user.ID, ip, userAgent)
	if err != nil {
		// История входов не должна ломать сам вход, поэтому только логируем.
		s.log.Warn("failed to save login history", zap.Uint("user_id", user.ID), zap.Error(err))
	}

	return &models.TokenResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresAt:    expiresAt,
	}, nil

}

func (s *MyUserService) Refresh(ctx context.Context, refreshToken string) (*models.TokenResponse, error) {

	tokenHash := security.HashToken(refreshToken)

	rt, err := s.repo.GetRefreshToken(ctx, tokenHash)
	if err != nil {
		return nil, err
	}

	if rt.IsRevoked || time.Now().After(rt.ExpiresAt) {
		_ = s.repo.DeleteRefreshToken(ctx, tokenHash)
		return nil, errs.ErrTokenInvalid
	}

	user, err := s.repo.GetUserById(ctx, rt.UserID)
	if err != nil {
		// Удалённый пользователь не должен продлевать сессию старым токеном.
		if errors.Is(err, errs.ErrUserNotFound) {
			_ = s.repo.DeleteRefreshToken(ctx, tokenHash)
			return nil, errs.ErrTokenInvalid
		}
		return nil, err
	}

	err = s.repo.DeleteRefreshToken(ctx, tokenHash)
	if err != nil {
		return nil, err
	}

	newAccessToken, expiresAt, err := s.jwtManager.GenerateAccessToken(user.ID, string(user.Role))
	if err != nil {
		return nil, err
	}

	newRefreshToken, err := s.jwtManager.GenerateRefreshToken()
	if err != nil {
		return nil, err
	}

	newHash := security.HashToken(newRefreshToken)
	refreshExpiresAt := time.Now().Add(refreshTokenTTL)

	err = s.repo.SaveRefreshTokens(ctx, user.ID, newHash, refreshExpiresAt)
	if err != nil {
		return nil, err
	}

	return &models.TokenResponse{
		AccessToken:  newAccessToken,
		RefreshToken: newRefreshToken,
		ExpiresAt:    expiresAt,
	}, nil
}

func (s *MyUserService) GetProfile(ctx context.Context, id uint) (*models.User, error) {
	return s.repo.GetUserById(ctx, id)
}

func (s *MyUserService) UpdateProfile(ctx context.Context, id uint, req *models.UpdateProfileRequest) error {
	if req.Name == "" {
		return errs.ErrEmptyName
	}
	return s.repo.UpdateUser(ctx, id, req.Name, req.Phone)
}

func (s *MyUserService) DeleteMe(ctx context.Context, id uint) error {
	return s.repo.SoftDeleteUser(ctx, id)
}

func (s *MyUserService) GetAllUsers(ctx context.Context) ([]models.User, error) {
	return s.repo.GetAllUsers(ctx)
}

func (s *MyUserService) ChangeRole(ctx context.Context, id uint, role string) error {
	var userRole models.UserRole
	switch role {
	case "admin":
		userRole = models.RoleAdmin
	case "user":
		userRole = models.RoleUser
	default:
		return errs.ErrInvalidRole
	}
	return s.repo.UpdateUserRole(ctx, id, userRole)
}

func (s *MyUserService) ChangePassword(ctx context.Context, id uint, oldPass, newPass string) error {
	user, err := s.repo.GetUserById(ctx, id)
	if err != nil {
		return err
	}
	err = s.hasher.Compare(user.PassworHash, oldPass)
	if err != nil {
		return errs.WrongOldPassword
	}

	newHash, err := s.hasher.Hash(newPass)
	if err != nil {
		return err
	}
	return s.repo.UpdatePassword(ctx, id, newHash)
}

func (s *MyUserService) GetLoginHistory(ctx context.Context, userID uint, role string) ([]models.LoginHistory, error) {
	isAdmin := (role == "admin")
	return s.repo.GetLoginHistory(ctx, userID, isAdmin)
}

// Logout удаляет refresh-токен, только если он принадлежит тому же пользователю,
// что и access-токен: чужую сессию так завершить нельзя.
func (s *MyUserService) Logout(ctx context.Context, userID uint, refreshToken string) error {
	tokenHash := security.HashToken(refreshToken)
	rt, err := s.repo.GetRefreshToken(ctx, tokenHash)
	if err != nil {
		return err
	}
	if rt.UserID != userID {
		return errs.ErrTokenInvalid
	}
	return s.repo.DeleteRefreshToken(ctx, tokenHash)
}
