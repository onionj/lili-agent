package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/attachments"
)

type incomingFile struct {
	ID   string `json:"file_id"`
	Name string `json:"file_name"`
	Size int64  `json:"file_size"`
}

func (m *Message) incomingFiles() []incomingFile {
	if count := len(m.Photos); count != 0 {
		// Telegram returns small to large versions of the same photo.
		file := m.Photos[count-1]
		file.Name = "photo.jpg"
		return []incomingFile{file}
	}
	if m.Document != nil {
		return []incomingFile{*m.Document}
	}
	if m.Voice != nil {
		file := *m.Voice
		file.Name = "voice.ogg"
		return []incomingFile{file}
	}
	if m.Audio != nil {
		return []incomingFile{*m.Audio}
	}
	return nil
}

func (b *Bot) SetTranscriber(transcriber attachments.Transcriber) {
	b.transcriber = transcriber
}

func (b *Bot) receiveAttachment(ctx context.Context, file incomingFile) (attachments.Received, error) {
	if file.ID == "" {
		return attachments.Received{}, errors.New("missing Telegram file ID")
	}
	if file.Size > attachments.TelegramMaxBytes {
		return attachments.Received{}, attachments.ErrTooLarge
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.apiBaseURL+"/getFile?file_id="+url.QueryEscape(file.ID), nil)
	if err != nil {
		return attachments.Received{}, errors.New("invalid Telegram API URL")
	}
	client := *b.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(req)
	if err != nil {
		return attachments.Received{}, errors.New("Telegram file lookup failed")
	}
	defer response.Body.Close()
	var result apiResponse[struct {
		Path string `json:"file_path"`
		Size int64  `json:"file_size"`
	}]
	err = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&result)
	if err != nil || response.StatusCode != http.StatusOK || !result.OK || !validFilePath(result.Result.Path) {
		return attachments.Received{}, errors.New("Telegram did not provide a file download path")
	}
	if result.Result.Size > attachments.TelegramMaxBytes {
		return attachments.Received{}, attachments.ErrTooLarge
	}

	base, err := url.Parse(b.apiBaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") {
		return attachments.Received{}, errors.New("invalid Telegram download URL")
	}
	// Resolve only paths supplied by getFile against the configured Telegram host.
	base.Path = path.Join(path.Dir(base.Path), "file", "bot"+b.token, result.Result.Path)
	base.RawPath, base.RawQuery, base.Fragment = "", "", ""
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return attachments.Received{}, errors.New("invalid Telegram file URL")
	}
	body, err := client.Do(req)
	if err != nil {
		return attachments.Received{}, errors.New("Telegram file download failed")
	}
	defer body.Body.Close()
	if body.StatusCode != http.StatusOK {
		return attachments.Received{}, errors.New("Telegram file download failed")
	}
	if body.ContentLength > attachments.TelegramMaxBytes {
		return attachments.Received{}, attachments.ErrTooLarge
	}
	if file.Name == "" {
		file.Name = path.Base(result.Result.Path)
	}
	return attachments.Save(b.workspaceDir, attachments.Input{Name: file.Name, Body: body.Body}, attachments.TelegramMaxBytes)
}

func validFilePath(value string) bool {
	if value == "" || strings.ContainsAny(value, "\\?#") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
