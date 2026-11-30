package handlers

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/web/templates"
)

const maxChatFieldBytes = 256 << 10

type chatSubmission struct {
	sessionID string
	message   string
	stream    string
	files     []attachments.Received
}

func (h *WebHandler) attachmentWorkspace() string {
	if h.env == nil {
		return ""
	}
	return h.env.WorkspaceDir
}

func (h *WebHandler) transcriber() attachments.Transcriber {
	if h.settingsStore != nil {
		return h.settingsStore.Get().Transcriber()
	}
	return settings.TranscriptionDefaults(h.env).Transcriber()
}

func (h *WebHandler) webUploadMiB() int {
	if h.env != nil && h.env.WebUploadMaxMiB > 0 {
		return min(h.env.WebUploadMaxMiB, 512)
	}
	return 100
}

func (h *WebHandler) receiveChatSubmission(c *gin.Context) (chatSubmission, error) {
	if c.ContentType() != "multipart/form-data" {
		return chatSubmission{
			sessionID: c.PostForm("session_id"),
			message:   c.PostForm("message"),
			stream:    c.PostForm("stream"),
		}, nil
	}

	fileLimit := int64(h.webUploadMiB()) << 20
	bodyLimit := fileLimit + (1 << 20) // Reserve room for multipart framing and text fields.
	if c.Request.ContentLength > bodyLimit {
		return chatSubmission{}, attachments.ErrTooLarge
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, bodyLimit)
	reader, err := c.Request.MultipartReader()
	if err != nil {
		return chatSubmission{}, err
	}

	workspace := h.attachmentWorkspace()
	submission := chatSubmission{}
	fields := make(map[string]string, 3)
	var total int64
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			submission.sessionID = fields["session_id"]
			submission.message = fields["message"]
			submission.stream = fields["stream"]
			return submission, nil
		}
		if err != nil {
			attachments.Remove(workspace, submission.files)
			return chatSubmission{}, err
		}

		switch key := part.FormName(); {
		case key == "attachments" && part.FileName() != "":
			if len(submission.files) >= attachments.MaxFiles {
				attachments.Remove(workspace, submission.files)
				return chatSubmission{}, attachments.ErrTooMany
			}
			file, err := attachments.Save(workspace, attachments.Input{Name: part.FileName(), Body: part}, fileLimit-total)
			if err != nil {
				attachments.Remove(workspace, submission.files)
				return chatSubmission{}, fmt.Errorf("save chat attachment: %w", err)
			}
			total += file.File.Size
			submission.files = append(submission.files, file)
		case key == "session_id" || key == "message" || key == "stream":
			value, err := io.ReadAll(io.LimitReader(part, maxChatFieldBytes+1))
			if err != nil || len(value) > maxChatFieldBytes {
				attachments.Remove(workspace, submission.files)
				if err != nil {
					return chatSubmission{}, err
				}
				return chatSubmission{}, attachments.ErrTooLarge
			}
			if _, exists := fields[key]; !exists {
				fields[key] = string(value)
			}
		default:
			attachments.Remove(workspace, submission.files)
			return chatSubmission{}, errors.New("unexpected multipart field")
		}
	}
}

func (h *WebHandler) writeChatUploadError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, attachments.ErrTooLarge), errors.As(err, &tooLarge):
		c.String(http.StatusRequestEntityTooLarge, templates.T(ctx, "Attachments can total up to %d MiB per message.", "سقف مجموع پیوست‌ها در هر پیام %d مگابایت است."), h.webUploadMiB())
	case errors.Is(err, attachments.ErrTooMany):
		c.String(http.StatusBadRequest, templates.T(ctx, "Attach up to four files per message.", "در هر پیام حداکثر چهار فایل بفرستید."))
	default:
		c.String(http.StatusBadRequest, templates.T(ctx, "Could not receive the attachment. Try again with a non-empty file.", "دریافت پیوست انجام نشد. دوباره با یک فایل غیرخالی امتحان کنید."))
	}
}
