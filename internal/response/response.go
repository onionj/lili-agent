package response

import (
	"errors"

	"github.com/onionj/lili-agent/internal/types"

	"github.com/gin-gonic/gin"
)

// Success sends a standardized successful API response.
func Success[T any](c *gin.Context, httpStatus int, data T) {
	response := types.APIResponse[T]{
		Code: int(types.CodeSuccessfulOperation),
		Msg:  types.GetMessage(types.CodeSuccessfulOperation),
		Data: data,
	}
	c.JSON(httpStatus, response)
}

// Abort sends a standardized error API response and aborts the request chain.
// Use this in middleware to stop further handler execution.
func Abort(c *gin.Context, err error) {
	var apiErr *types.APIError

	if errors.As(err, &apiErr) {
		response := types.APIResponse[any]{
			Code: int(apiErr.Code),
			Msg:  types.GetMessage(apiErr.Code, apiErr.Params...),
			Data: apiErr.Data,
		}
		if apiErr.Err != nil {
			if response.Data == nil {
				response.Data = gin.H{"error": apiErr.Err.Error()}
			}
		}
		c.AbortWithStatusJSON(apiErr.HTTPStatus, response)
		return
	}

	response := types.APIResponse[any]{
		Code: int(types.CodeInternalError),
		Msg:  types.GetMessage(types.CodeInternalError),
		Data: nil,
	}
	c.AbortWithStatusJSON(types.ErrInternalError.HTTPStatus, response)
}

// Error sends a standardized error API response.
// It automatically determines the correct HTTP status code and message.
func Error(c *gin.Context, err error) {
	var apiErr *types.APIError

	// Check if the error is an APIError
	if errors.As(err, &apiErr) {
		response := types.APIResponse[any]{
			Code: int(apiErr.Code),
			Msg:  types.GetMessage(apiErr.Code, apiErr.Params...),
			Data: apiErr.Data,
		}
		if apiErr.Err != nil {
			if response.Data == nil {
				response.Data = gin.H{"error": apiErr.Err.Error()}
			}
		}

		c.JSON(apiErr.HTTPStatus, response)
		return
	}

	// Handle as an internal server error by default
	response := types.APIResponse[any]{
		Code: int(types.CodeInternalError),
		Msg:  types.GetMessage(types.CodeInternalError),
		Data: nil,
	}
	c.JSON(types.ErrInternalError.HTTPStatus, response)
}
