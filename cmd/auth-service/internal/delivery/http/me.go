package http

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/cmd/auth-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

const maxFullNameRunes = 120

var errInvalidFullName = errors.New("full name must be 1-120 characters without control characters")

func validateFullName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxFullNameRunes {
		return "", errInvalidFullName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errInvalidFullName
		}
	}
	return name, nil
}

func bearerToken(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) > 7 && strings.EqualFold(header[:7], "bearer ") {
		return strings.TrimSpace(header[7:])
	}
	return ""
}

func (h *AuthHandler) meError(w http.ResponseWriter, r *http.Request, err error, fallback string) {
	switch {
	case errors.Is(err, usecase.ErrInvalidToken):
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Access token is invalid or expired")
	case errors.Is(err, usecase.ErrAccountDisabled):
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, usecase.ErrWrongPassword):
		response.Error(w, r, http.StatusUnauthorized, "WRONG_PASSWORD", err.Error())
	case errors.Is(err, usecase.ErrPasswordUnchanged):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", fallback)
	}
}

// GetMe handles GET /me
func (h *AuthHandler) GetMe(w http.ResponseWriter, r *http.Request) {
	me, err := h.authUsecase.GetMe(r.Context(), bearerToken(r))
	if err != nil {
		h.meError(w, r, err, "Failed to load account")
		return
	}
	response.JSON(w, r, http.StatusOK, me)
}

// UpdateMe handles PATCH /me
func (h *AuthHandler) UpdateMe(w http.ResponseWriter, r *http.Request) {
	var req domain.UpdateMeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	name, err := validateFullName(req.FullName)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	req.FullName = name
	me, err := h.authUsecase.UpdateMe(r.Context(), bearerToken(r), &req)
	if err != nil {
		h.meError(w, r, err, "Failed to update account")
		return
	}
	response.JSON(w, r, http.StatusOK, me)
}

// ChangePassword handles POST /me/password
func (h *AuthHandler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	var req domain.ChangePasswordRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if req.CurrentPassword == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "current_password is required")
		return
	}
	if err := validatePassword(req.NewPassword); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	tokens, err := h.authUsecase.ChangePassword(r.Context(), bearerToken(r), &req)
	if err != nil {
		h.meError(w, r, err, "Failed to change password")
		return
	}
	h.writeTokenResponse(w, r, tokens, h.rememberFromRequest(r), false)
}
