package attachments

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// This synthesized phrase contains no user audio.
//
//go:embed transcription-sample.wav
var transcriptionSample []byte

type audioCatalogItem struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	Type         string          `json:"type"`
	Capabilities json.RawMessage `json:"capabilities"`
}

type TranscriptionModels struct {
	Suggested []string
	Other     []string
}

func (t Transcriber) ListTranscriptionModels(ctx context.Context) (TranscriptionModels, error) {
	models := map[string]bool{}
	standard, standardErr := t.audioCatalog(ctx, "/models")
	for _, entry := range standard {
		if id := strings.TrimSpace(entry.ID); id != "" {
			models[id] = models[id] || entry.isTranscriptionCandidate()
		}
	}
	// Some compatible providers expose a more specific catalog.
	extensionErr := standardErr
	if strings.TrimRight(t.BaseURL, "/") != "https://api.openai.com/v1" {
		var speech []audioCatalogItem
		speech, extensionErr = t.audioCatalog(ctx, "/models/stt")
		for _, entry := range speech {
			if id := strings.TrimSpace(entry.ID); id != "" {
				models[id] = true
			}
		}
	}
	if standardErr != nil && extensionErr != nil {
		return TranscriptionModels{}, standardErr
	}
	var list TranscriptionModels
	for id, suggested := range models {
		if suggested {
			list.Suggested = append(list.Suggested, id)
		} else {
			list.Other = append(list.Other, id)
		}
	}
	slices.Sort(list.Suggested)
	slices.Sort(list.Other)
	return list, nil
}

func (m audioCatalogItem) isTranscriptionCandidate() bool {
	for _, kind := range []string{m.Kind, m.Type} {
		switch strings.ToLower(kind) {
		case "stt", "asr", "speech-to-text", "transcription":
			return true
		}
	}
	name := strings.ToLower(m.ID[strings.LastIndex(m.ID, "/")+1:])
	var capabilities struct {
		Transcription bool `json:"transcription"`
	}
	_ = json.Unmarshal(m.Capabilities, &capabilities)
	return capabilities.Transcription || strings.Contains(name, "whisper") ||
		strings.Contains(name, "transcribe") || strings.HasPrefix(name, "scribe") ||
		strings.HasPrefix(name, "parakeet") || strings.Contains(name, "-asr")
}

func (t Transcriber) audioCatalog(ctx context.Context, path string) ([]audioCatalogItem, error) {
	if t.BaseURL == "" {
		return nil, errors.New("missing model API URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(t.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	t.authorize(req)
	client := speechHTTPClient(4 * time.Second)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("model catalog is unavailable")
	}
	var catalog struct {
		Data []audioCatalogItem `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&catalog); err != nil {
		return nil, err
	}
	if catalog.Data == nil {
		return nil, errors.New("invalid model catalog")
	}
	return catalog.Data, nil
}

func (t Transcriber) TestTranscription(ctx context.Context) error {
	text, err := t.transcribe(ctx, "voice-test.wav", bytes.NewReader(transcriptionSample))
	if err != nil {
		return err
	}
	text = strings.ToLower(text)
	if !strings.Contains(text, "bicycle") || !strings.Contains(text, "outside") {
		return errors.New("the model did not recognize the test recording")
	}
	return nil
}
