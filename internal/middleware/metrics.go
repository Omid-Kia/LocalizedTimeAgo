package middleware

import (
	"time"

	"github.com/labstack/echo/v4"
)

type MetricsRecorder interface {
	ObserveRequest(route, method string, status int, d time.Duration)
}

func Metrics(m MetricsRecorder) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			start := time.Now()
			err := next(c)
			if err != nil {
				c.Error(err)
				err = nil
			}
			route := c.Path()
			if route == "" {
				route = "unmatched"
			}
			m.ObserveRequest(route, c.Request().Method, c.Response().Status, time.Since(start))
			return err
		}
	}
}
