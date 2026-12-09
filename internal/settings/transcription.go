package settings

import (
	"errors"
	"net/url"
	"strings"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/attachments"
)

const OpenAITranscriptionModel = "gpt-transcribe"

func (s *Settings) applyTranscriptionEnv(env *envs.Env) {
	s.STTBaseURL = env.STTBaseURL
	s.STTAPIKey = env.STTAPIKey
	s.STTModel = env.STTModel
	s.STTEnabled = strings.TrimSpace(env.STTModel) != ""
}

// TranscriptionDefaults serves entry points without a persisted settings store.
func TranscriptionDefaults(env *envs.Env) Settings {
	if env == nil {
		return Settings{}
	}
	st := Settings{RouterBaseURL: env.RouterBaseURL, RouterAPIKey: env.RouterAPIKey}
	st.applyTranscriptionEnv(env)
	return st
}

// TranscriptionConnection returns the selected connection even while transcription is off.
func (s Settings) TranscriptionConnection() (string, string) {
	baseURL, key := strings.TrimSpace(s.STTBaseURL), s.STTAPIKey
	if baseURL == "" {
		baseURL, key = strings.TrimSpace(s.RouterBaseURL), s.RouterAPIKey
	}
	return strings.TrimRight(baseURL, "/"), key
}

func (s Settings) Transcriber() attachments.Transcriber {
	if !s.STTEnabled {
		return attachments.Transcriber{}
	}
	baseURL, key := s.TranscriptionConnection()
	model := strings.TrimSpace(s.STTModel)
	if model == "" && baseURL == "https://api.openai.com/v1" {
		model = OpenAITranscriptionModel
	}
	return attachments.Transcriber{BaseURL: baseURL, APIKey: key, Model: model}
}

var (
	ErrTranscriptionURL   = errors.New("invalid transcription base URL")
	ErrTranscriptionModel = errors.New("transcription model is required for this provider")
)

func (s Settings) ValidateTranscription() error {
	if !s.STTEnabled {
		return nil
	}
	voice := s.Transcriber()
	target, err := url.Parse(voice.BaseURL)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") ||
		target.Hostname() == "" || target.User != nil || target.ForceQuery ||
		target.RawQuery != "" || target.Fragment != "" {
		return ErrTranscriptionURL
	}
	if voice.Model == "" {
		return ErrTranscriptionModel
	}
	return nil
}
