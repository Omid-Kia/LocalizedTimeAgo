package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/model"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/repository"
	"gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go/internal/service"
)

type URLShortener interface {
	Shorten(ctx context.Context, longURL string) (model.URLModel, error)
	Resolve(ctx context.Context, code string) (model.URLModel, error)
}

type URLHandler struct {
	svc     URLShortener
	baseURL string
}

type createURLRequest struct {
	URL string `json:"url" form:"url"`
}

type createURLResponse struct {
	Code     string `json:"code"`
	ShortURL string `json:"short_url"`
	LongURL  string `json:"long_url"`
}

type errorResponse struct {
	Status int       `json:"status"`
	Data   errorData `json:"data"`
}

type errorData struct {
	Data    string `json:"data"`
	Message string `json:"message"`
}

func NewURLHandler(svc URLShortener, baseURL string) *URLHandler {
	return &URLHandler{svc: svc, baseURL: baseURL}
}

func mapError(c echo.Context, err error) error {
	switch {
	case errors.Is(err, service.ErrInvalidURL):
		return errorBuilder(c, http.StatusBadRequest, errorData{Message: "Invalid URL"})
	case errors.Is(err, repository.ErrNotFound):
		return errorBuilder(c, http.StatusNotFound, errorData{Message: "Not found"})
	case errors.Is(err, service.ErrCodeGeneration):
		return errorBuilder(c, http.StatusServiceUnavailable, errorData{Message: "unavailable"})
	default:
		logrus.WithError(err).Error("unhandled error")
		return errorBuilder(c, http.StatusInternalServerError, errorData{Message: "internal server error"})
	}
}

func responseBuilder(c echo.Context, status int, body any) error {
	return c.JSON(status, body)
}

func errorBuilder(c echo.Context, status int, errorData errorData) error {
	if errorData.Message == "" {
		errorData.Message = errorData.Data
	}
	if errorData.Data == "" {
		errorData.Data = errorData.Message
	}

	if errorData.Message == "" && errorData.Data == "" {
		errorData.Data = "unknown message"
		errorData.Message = "unknown message"
	}
	err := errorResponse{
		Status: status,
		Data:   errorData,
	}
	return c.JSON(status, err)
}

func (h *URLHandler) Create(c echo.Context) error {
	var req createURLRequest
	if err := c.Bind(&req); err != nil {
		return errorBuilder(c, http.StatusBadRequest, errorData{Message: "invalid JSON"})
	}
	u, err := h.svc.Shorten(c.Request().Context(), req.URL)
	if err != nil {
		return mapError(c, err)
	}
	return responseBuilder(c, http.StatusCreated, createURLResponse{
		Code:     u.Code,
		ShortURL: h.baseURL + "/" + u.Code,
		LongURL:  u.LongURL,
	})
}

func (h *URLHandler) Redirect(c echo.Context) error {
	code := c.Param("code")
	u, err := h.svc.Resolve(c.Request().Context(), code)
	if err != nil {
		return mapError(c, err)
	}
	return c.Redirect(http.StatusFound, u.LongURL)
}
