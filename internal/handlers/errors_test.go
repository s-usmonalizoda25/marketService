package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/s-usmonalizoda25/marketService/pkg/errs"
	"github.com/s-usmonalizoda25/marketService/pkg/logger"
	"go.uber.org/zap"
)

func TestHandleError(t *testing.T) {
	log := &logger.Logger{Logger: zap.NewNop()}

	tests := []struct {
		err  error
		want int
	}{
		{errs.ErrInvalidCredentials, http.StatusUnauthorized},
		{errs.ErrOrderNotFound, http.StatusNotFound},
		{errs.ErrAccessDenied, http.StatusForbidden},
		{errs.ErrEmailAlreadyExists, http.StatusConflict},
		{errs.ErrInvalidStatus, http.StatusBadRequest},
		{errs.ErrEmptyName, http.StatusBadRequest},
		{errs.ErrInvalidRole, http.StatusBadRequest},
		{errs.ErrTooManyRequests, http.StatusTooManyRequests},
		{errs.ErrTooManyAttempts, http.StatusTooManyRequests},
		{fmt.Errorf("wrapped: %w", errs.ErrOrderNotFound), http.StatusNotFound},
		{errors.New("db is down"), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		w := httptest.NewRecorder()
		HandleError(w, log, tt.err)
		if w.Code != tt.want {
			t.Errorf("%v: got %d, want %d", tt.err, w.Code, tt.want)
		}
	}
}
