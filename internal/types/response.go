package types

import (
	"fmt"
	"net/http"
)

// MessageCode is a custom type for response message codes.
type MessageCode int

// List of message codes
const (
	CodeSuccessfulOperation         MessageCode = 0
	CodeInternalError               MessageCode = 1
	CodeNotFound                    MessageCode = 2
	CodeBadRequest                  MessageCode = 3
	CodeInputError                  MessageCode = 4
	CodeOperationFailed             MessageCode = 5
	CodeIncorrectUsernameOrPassword MessageCode = 6
	CodeInactiveUser                MessageCode = 7
	CodePermissionError             MessageCode = 8
	CodeAlreadyExistObject          MessageCode = 9
	CodeNotAuthorized               MessageCode = 10
	CodeNotImplemented              MessageCode = 17
	CodeIsRequired                  MessageCode = 18
	CodeTooManyRequests             MessageCode = 21
	CodeInvalidCaptcha              MessageCode = 22
	CodeTicketNotFound              MessageCode = 23
	CodeTicketClosed                MessageCode = 24
	CodeInvalidPhoneNumber          MessageCode = 25
	CodeInvalidOTP                  MessageCode = 26
	CodeOTPTooSoon                  MessageCode = 27
	CodePhoneBlocked                MessageCode = 28
	CodeSMSFailed                   MessageCode = 29
)

var englishMessages = map[MessageCode]string{
	CodeSuccessfulOperation:         "Successful Operation",
	CodeInternalError:               "Internal Error",
	CodeNotFound:                    "Not Found",
	CodeBadRequest:                  "Bad Request",
	CodeInputError:                  "Input Error",
	CodeOperationFailed:             "Operation Failed",
	CodeIncorrectUsernameOrPassword: "Invalid Username Or Password",
	CodeInactiveUser:                "Inactive User",
	CodePermissionError:             "You do not have the required access.",
	CodeAlreadyExistObject:          "Object already exists.",
	CodeNotAuthorized:               "Not Authorized",
	CodeNotImplemented:              "Not implemented.",
	CodeIsRequired:                  "%s field is required.",
	CodeTooManyRequests:             "Too many requests. Please try again later.",
	CodeInvalidCaptcha:              "Captcha is wrong or expired.",
	CodeTicketNotFound:              "Ticket not found.",
	CodeTicketClosed:                "The ticket is closed.",
	CodeInvalidPhoneNumber:          "Phone number must be 11 digits starting with 09.",
	CodeInvalidOTP:                  "The code is wrong or expired.",
	CodeOTPTooSoon:                  "Wait a minute before asking for a new code.",
	CodePhoneBlocked:                "This phone number is temporarily blocked.",
	CodeSMSFailed:                   "The SMS could not be sent. Try again later.",
}

var persianMessages = map[MessageCode]string{
	CodeSuccessfulOperation:         "عملیات موفق",
	CodeInternalError:               "خطای داخلی",
	CodeNotFound:                    "پیدا نشد",
	CodeBadRequest:                  "درخواست نامعتبر",
	CodeInputError:                  "ورودی نامعتبر",
	CodeOperationFailed:             "عملیات ناموفق",
	CodeIncorrectUsernameOrPassword: "نام کاربری یا رمز عبور نامعتبر است",
	CodeInactiveUser:                "کاربر غیرفعال است",
	CodePermissionError:             "سطح دسترسی غیرمجاز",
	CodeAlreadyExistObject:          "رکورد تکراری",
	CodeNotAuthorized:               "نام کاربری یا رمز عبور وارد نشده است",
	CodeNotImplemented:              "سرویس مورد نظر پیاده سازی نشده است",
	CodeIsRequired:                  "فیلد %s اجباری است",
	CodeTooManyRequests:             "تعداد درخواست‌ها بیش از حد مجاز است. لطفا بعدا تلاش کنید.",
	CodeInvalidCaptcha:              "کد امنیتی نادرست یا منقضی شده است. لطفاً دوباره تلاش نمایید.",
	CodeTicketNotFound:              "درخواست یافت نشد",
	CodeTicketClosed:                "این درخواست بسته شده است و امکان ارسال پیام جدید وجود ندارد.",
	CodeInvalidPhoneNumber:          "شماره تماس باید ۱۱ رقم بوده و با ۰۹ شروع شود",
	CodeInvalidOTP:                  "کد وارد شده نادرست یا منقضی شده است",
	CodeOTPTooSoon:                  "برای دریافت کد جدید کمی صبر کنید",
	CodePhoneBlocked:                "این شماره موقتاً مسدود شده است. لطفاً بعداً تلاش کنید.",
	CodeSMSFailed:                   "ارسال پیامک ناموفق بود. لطفاً دوباره تلاش کنید.",
}

// GetMessage retrieves a message by its code and formats it.
func GetMessage(code MessageCode, params ...any) string {
	message := persianMessages[code]
	if len(params) > 0 {
		return fmt.Sprintf(message, params...)
	}

	return message
}

// GetMessageEnglish retrieves a message by its code and formats it.
func GetMessageEnglish(code MessageCode, params ...any) string {
	message := englishMessages[code]
	if len(params) > 0 {
		return fmt.Sprintf(message, params...)
	}

	return message
}

// APIResponse is the generic structure for all API responses.
type APIResponse[T any] struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data T      `json:"data"`
}

type SwaggerResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

// APIError represents a custom error that can be returned from an API handler.
// It includes an HTTP status code, a message code, and optional error details.
type APIError struct {
	HTTPStatus int
	Code       MessageCode
	Params     []any
	Err        error
	Data       any
}

// Error returns the error message.
func (e APIError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return GetMessageEnglish(e.Code, e.Params...)
}

// NewAPIError creates a new APIError.
func NewAPIError(httpStatus int, code MessageCode, err error, params ...any) *APIError {
	return &APIError{
		HTTPStatus: httpStatus,
		Code:       code,
		Err:        err,
		Params:     params,
	}
}

// WithError adds a new error to an existing APIError, returning a new APIError instance.
func (e *APIError) WithError(err error) *APIError {
	return &APIError{
		HTTPStatus: e.HTTPStatus,
		Code:       e.Code,
		Params:     e.Params,
		Data:       e.Data,
		Err:        err,
	}
}

// WithData
func (e *APIError) WithData(data any) *APIError {
	return &APIError{
		HTTPStatus: e.HTTPStatus,
		Code:       e.Code,
		Err:        e.Err,
		Params:     e.Params,
		Data:       data,
	}
}

// Standard API errors
var (
	ErrInternalError      = NewAPIError(http.StatusInternalServerError, CodeInternalError, nil)
	ErrNotFound           = NewAPIError(http.StatusNotFound, CodeNotFound, nil)
	ErrBadRequest         = NewAPIError(http.StatusBadRequest, CodeBadRequest, nil)
	ErrUnauthorized       = NewAPIError(http.StatusUnauthorized, CodeNotAuthorized, nil)
	ErrPermissionError    = NewAPIError(http.StatusForbidden, CodePermissionError, nil)
	ErrAlreadyExistObject = NewAPIError(http.StatusConflict, CodeAlreadyExistObject, nil)
	ErrTooManyRequests    = NewAPIError(http.StatusTooManyRequests, CodeTooManyRequests, nil)
	ErrInputError         = NewAPIError(http.StatusUnprocessableEntity, CodeInputError, nil)
	ErrInvalidCaptcha     = NewAPIError(http.StatusUnprocessableEntity, CodeInvalidCaptcha, nil)
	ErrInvalidPhoneNumber = NewAPIError(http.StatusUnprocessableEntity, CodeInvalidPhoneNumber, nil)
	ErrTicketNotFound     = NewAPIError(http.StatusNotFound, CodeTicketNotFound, nil)
	ErrTicketClosed       = NewAPIError(http.StatusConflict, CodeTicketClosed, nil)
	ErrInvalidOTP         = NewAPIError(http.StatusUnprocessableEntity, CodeInvalidOTP, nil)
	ErrOTPTooSoon         = NewAPIError(http.StatusTooManyRequests, CodeOTPTooSoon, nil)
	ErrPhoneBlocked       = NewAPIError(http.StatusForbidden, CodePhoneBlocked, nil)
	ErrSMSFailed          = NewAPIError(http.StatusBadGateway, CodeSMSFailed, nil)
)
