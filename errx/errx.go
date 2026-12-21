package errx

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
)

// Error 表示 Tenon 统一的业务与系统错误模型。
type Error struct {
	Code       string         `json:"code"`
	Message    string         `json:"message"`
	HTTPStatus int            `json:"-"`
	Details    map[string]any `json:"details,omitempty"`
	Cause      error          `json:"-"`
}

// Error 实现标准 error 接口。
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return fmt.Sprintf("[%s] %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

// Unwrap 返回底层原始错误，支持 errors.Is 与 errors.As 链路追踪。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is 支持按错误码进行 errors.Is 匹配。
func (e *Error) Is(target error) bool {
	if e == nil || target == nil {
		return false
	}
	var other *Error
	if errors.As(target, &other) {
		return e.Code != "" && e.Code == other.Code
	}
	return false
}

// clone 复制错误对象，避免链式修饰污染预定义错误实例。
func (e *Error) clone() *Error {
	cp := *e
	if len(e.Details) > 0 {
		cp.Details = maps.Clone(e.Details)
	}
	return &cp
}

// WithMessage 返回替换了提示文案的错误副本。
func (e *Error) WithMessage(message string) *Error {
	cp := e.clone()
	cp.Message = message
	return cp
}

// WithCause 返回附加底层原因的错误副本。
func (e *Error) WithCause(cause error) *Error {
	cp := e.clone()
	cp.Cause = cause
	return cp
}

// WithDetail 返回附加结构化详情字段的错误副本。
func (e *Error) WithDetail(key string, value any) *Error {
	cp := e.clone()
	if cp.Details == nil {
		cp.Details = make(map[string]any, 1)
	}
	cp.Details[key] = value
	return cp
}

// New 创建标准 Error 实例。
func New(code string, httpStatus int, message string) *Error {
	if httpStatus <= 0 {
		httpStatus = http.StatusInternalServerError
	}
	return &Error{
		Code:       code,
		Message:    message,
		HTTPStatus: httpStatus,
	}
}

// Wrap 基于已有错误创建包装后的 Error 实例。
func Wrap(cause error, code string, httpStatus int, message string) *Error {
	return New(code, httpStatus, message).WithCause(cause)
}

// BadRequest 创建 400 请求参数错误。
func BadRequest(code, message string) *Error {
	return New(code, http.StatusBadRequest, message)
}

// Unauthorized 创建 401 未认证错误。
func Unauthorized(code, message string) *Error {
	return New(code, http.StatusUnauthorized, message)
}

// Forbidden 创建 403 无权限错误。
func Forbidden(code, message string) *Error {
	return New(code, http.StatusForbidden, message)
}

// NotFound 创建 404 资源不存在错误。
func NotFound(code, message string) *Error {
	return New(code, http.StatusNotFound, message)
}

// Conflict 创建 409 资源冲突错误。
func Conflict(code, message string) *Error {
	return New(code, http.StatusConflict, message)
}

// TooManyRequests 创建 429 请求过于频繁错误。
func TooManyRequests(code, message string) *Error {
	return New(code, http.StatusTooManyRequests, message)
}

// Internal 创建 500 内部服务错误。
func Internal(code, message string) *Error {
	return New(code, http.StatusInternalServerError, message)
}

// Unavailable 创建 503 服务不可用错误。
func Unavailable(code, message string) *Error {
	return New(code, http.StatusServiceUnavailable, message)
}

// FromError 从错误链中提取 *Error。
func FromError(err error) (*Error, bool) {
	if err == nil {
		return nil, false
	}
	var target *Error
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}

// HTTPStatus 解析错误对应的 HTTP 状态码，非 errx.Error 默认返回 500。
func HTTPStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	if e, ok := FromError(err); ok && e.HTTPStatus > 0 {
		return e.HTTPStatus
	}
	return http.StatusInternalServerError
}
