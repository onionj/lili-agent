package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/pkg/llm"
)

const (
	MaxFiles         = 4
	TelegramMaxBytes = 20 << 20
	maxTranscription = 20 << 20
	maxImage         = 4 << 20
)

var ErrTooLarge = errors.New("attachment exceeds the size limit")
var ErrTooMany = errors.New("too many attachments")

type Transcriber struct {
	BaseURL string
	APIKey  string
	Model   string
}

type Input struct {
	Name string
	Body io.Reader
}

type Received struct {
	File        llm.Attachment
	SHA256      [sha256.Size]byte
	Image       string
	Excerpt     string
	Voice       bool
	Transcribed bool
}

func Save(workspace string, input Input, maxBytes int64) (Received, error) {
	if workspace == "" {
		workspace = "workspace"
	}
	if err := os.MkdirAll(workspace, 0700); err != nil {
		return Received{}, err
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return Received{}, err
	}
	defer root.Close()

	name := safeName(input.Name)
	dir := filepath.Join("uploads", time.Now().UTC().Format("2006-01"), uuid.NewString())
	if err := root.MkdirAll(dir, 0700); err != nil {
		return Received{}, err
	}
	path := filepath.Join(dir, name)
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		_ = root.Remove(dir)
		return Received{}, err
	}
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(input.Body, maxBytes+1))
	if err := errors.Join(copyErr, file.Close()); err != nil || n == 0 || n > maxBytes {
		_ = root.RemoveAll(dir)
		if n > maxBytes {
			return Received{}, ErrTooLarge
		}
		if err != nil {
			return Received{}, err
		}
		return Received{}, errors.New("empty attachment")
	}
	received := Received{File: llm.Attachment{Name: name, Path: filepath.ToSlash(path), Size: n}}
	copy(received.SHA256[:], hash.Sum(nil))
	if err := inspect(root, path, &received); err != nil {
		_ = root.RemoveAll(dir)
		return Received{}, err
	}
	return received, nil
}

// Remove discards files from an incomplete upload batch.
func Remove(workspace string, received []Received) {
	if workspace == "" {
		workspace = "workspace"
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return
	}
	defer root.Close()
	for _, input := range received {
		_ = root.RemoveAll(filepath.Dir(input.File.Path))
	}
}

func safeName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || name == "/" || len(name) > 200 {
		return "attachment"
	}
	return name
}

func inspect(root *os.Root, path string, received *Received) error {
	file, err := root.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	const previewBytes = 8192
	header, err := io.ReadAll(io.LimitReader(file, previewBytes+1))
	if err != nil {
		return err
	}
	extension := strings.ToLower(filepath.Ext(path))
	mediaType := http.DetectContentType(header)
	switch mediaType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		if received.File.Size <= maxImage {
			received.File.Image = true
			remaining, err := io.ReadAll(io.LimitReader(file, maxImage-int64(len(header))))
			if err != nil {
				return err
			}
			received.Image = "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(append(header, remaining...))
		} else {
			received.Excerpt = "Image is too large for inline vision. The original file is available in the workspace."
		}
	case "application/ogg", "audio/ogg", "audio/mpeg", "audio/wave", "audio/flac":
		received.Voice = true
	default:
		switch extension {
		case ".ogg", ".oga", ".opus", ".wav", ".mp3", ".flac", ".m4a", ".aac", ".webm":
			received.Voice = true
		case ".txt", ".md", ".csv", ".tsv", ".json", ".jsonl", ".xml", ".yaml", ".yml", ".log":
			if len(header) > previewBytes {
				end := previewBytes
				for end > previewBytes-utf8.UTFMax && !utf8.RuneStart(header[end]) {
					end--
				}
				header = header[:end]
			}
			if utf8.Valid(header) && !bytes.ContainsRune(header, 0) {
				received.Excerpt = string(header)
				if received.File.Size > int64(len(header)) {
					received.Excerpt += "\n[Preview truncated. Read the saved file for the rest.]"
				}
			}
		}
	}
	return nil
}

func (t Transcriber) Transcribe(ctx context.Context, workspace string, item Received) (string, error) {
	if strings.TrimSpace(t.BaseURL) == "" || strings.TrimSpace(t.Model) == "" {
		return "", errors.New("speech-to-text is not configured")
	}
	if item.File.Size > maxTranscription {
		return "", errors.New("audio is larger than the 20 MiB transcription limit")
	}
	if workspace == "" {
		workspace = "workspace"
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", err
	}
	defer root.Close()
	file, err := root.Open(item.File.Path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	return t.transcribe(ctx, item.File.Name, file)
}

func (t Transcriber) transcribe(ctx context.Context, filename string, audio io.Reader) (string, error) {

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if n, err := io.Copy(part, io.LimitReader(audio, maxTranscription+1)); err != nil || n > maxTranscription {
		return "", errors.New("could not read audio for transcription")
	}
	if err := form.WriteField("model", t.Model); err != nil {
		return "", err
	}
	if err := form.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+"/audio/transcriptions", &body)
	if err != nil {
		return "", errors.New("invalid transcription service URL")
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	t.authorize(req)
	client := speechHTTPClient(60 * time.Second)
	response, err := client.Do(req)
	if err != nil {
		return "", errors.New("could not reach the transcription service")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("transcription service returned HTTP %d", response.StatusCode)
	}
	var result struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 256<<10)).Decode(&result); err != nil {
		return "", errors.New("invalid transcription service response")
	}
	text := strings.TrimSpace(result.Text)
	if text == "" {
		return "", errors.New("no speech was recognized")
	}
	return text, nil
}

func (t Transcriber) authorize(req *http.Request) {
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
}

func speechHTTPClient(timeout time.Duration) http.Client {
	return http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

type turnKey struct{}

type TurnInput struct {
	Files       []Received
	Workspace   string
	Transcriber Transcriber
}

func WithTurn(ctx context.Context, input TurnInput) context.Context {
	return context.WithValue(ctx, turnKey{}, input)
}

func Turn(ctx context.Context) TurnInput {
	input, _ := ctx.Value(turnKey{}).(TurnInput)
	return input
}

// Prepare adds speech transcripts to the user's message and keeps other previews turn-scoped.
func Prepare(ctx context.Context, workspace string, transcriber Transcriber, message string, received []Received) string {
	var text strings.Builder
	text.WriteString(message)
	for i := range received {
		if !received[i].Voice || ctx.Err() != nil {
			continue
		}
		transcript, err := transcriber.Transcribe(ctx, workspace, received[i])
		if err != nil {
			received[i].Excerpt = "Speech-to-text unavailable: " + err.Error() + "."
			continue
		}
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		received[i].Transcribed = true
		text.WriteString(transcript)
	}
	return text.String()
}

func ModelText(text string, files []llm.Attachment) string {
	var output strings.Builder
	output.WriteString(text)
	for _, file := range files {
		fmt.Fprintf(&output, "\n[User attachment: %q, workspace path: %q]", file.Name, file.Path)
	}
	return strings.TrimSpace(output.String())
}
