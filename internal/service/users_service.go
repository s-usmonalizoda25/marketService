package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/s-usmonalizoda25/marketService/internal/infrastructure/security"
	"github.com/s-usmonalizoda25/marketService/internal/models"
	"github.com/s-usmonalizoda25/marketService/internal/repository"
	"github.com/s-usmonalizoda25/marketService/pkg/cache"
	"github.com/s-usmonalizoda25/marketService/pkg/errs"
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
	Logout(ctx context.Context, refreshToken string) error
}

type MyUserService struct {
	repo       repository.UserRepo
	hasher     *security.BcryptHasher
	jwtManager *security.JWTManager
	cache      cache.MemoryCache
	mailer     EmailSender
}

type EmailSender interface {
	SendOTP(ctx context.Context, email string, code string) error
}

func NewMyUserService(repo repository.UserRepo, hasher *security.BcryptHasher, jwtManager *security.JWTManager, cache cache.MemoryCache, mailer EmailSender) *MyUserService {
	return &MyUserService{
		repo:       repo,
		hasher:     hasher,
		jwtManager: jwtManager,
		cache:      cache,
		mailer:     mailer,
	}
}

func (s *MyUserService) RegisterRequest(req models.RegisterReq) error {
	_, found := s.cache.Get("linit:" + req.Email)
	if found {
		return errs.ErrTooManyRequests
	}
	otp, err := security.GenerateOTP()
	if err != nil {
		return err
	}

	err = s.mailer.SendOTP(context.Background(), req.Email, otp)
	if err != nil {
		return err
	}

	s.cache.Set("limit:"+req.Email, true, 2*time.Minute)

	waitingUser := models.WaitingUser{
		User: models.User{
			Name:  req.Name,
			Email: req.Email,
			Phone: req.Phone,
		},
		Password:  req.Password,
		Otp:       otp,
		CreatedAt: time.Now(),
	}

	s.cache.Set(req.Email, waitingUser, 10*time.Minute)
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

	if time.Since(inwaiting.CreatedAt) > 10*time.Minute {
		s.cache.Remove(req.Email)
		return 0, errs.ErrOtpExpired
	}

	if inwaiting.Otp != req.Code {
		inwaiting.Attempts++
		if inwaiting.Attempts >= 3 {
			s.cache.Remove(req.Email)
			return 0, errs.ErrTooManyAttempts
		}
		s.cache.Set(req.Email, inwaiting, 10*time.Minute)
		return 0, errs.ErrInvalidOtp
	}

	hashedPassword, err := s.hasher.Hash(inwaiting.Password)
	if err != nil {
		return 0, err
	}

	id, err := s.repo.CreateUser(ctx, &models.RegisterRequest{
		Name:  inwaiting.User.Name,
		Email: inwaiting.User.Email,
		Phone: inwaiting.User.Phone,
	}, hashedPassword)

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

	refreshExpiresAt := time.Now().Add(30 * 24 * time.Hour)

	tokenHash := security.HashToken(refreshToken)
	err = s.repo.SaveRefreshTokens(ctx, user.ID, tokenHash, refreshExpiresAt)
	if err != nil {
		return nil, err
	}

	err = s.repo.SaveLoginHistory(ctx, user.ID, ip, userAgent)
	if err != nil {
		fmt.Printf("ERROR: failed to save login history: %v\n", err)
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
	refreshExpiresAt := time.Now().Add(7 * 24 * time.Hour)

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

func (s *MyUserService) Logout(ctx context.Context, refreshToken string) error {
	tokenHash := security.HashToken(refreshToken)
	return s.repo.DeleteRefreshToken(ctx, tokenHash)
}
