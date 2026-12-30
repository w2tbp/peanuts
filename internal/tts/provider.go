// Package tts synthesizes speech audio through pluggable providers and stores
// the resulting files under the media directory for channel delivery.
package tts

import (
	"context"
	"errors"
	"strings"
)

var (
	ErrDisabled          = errors.New("tts: disabled")
	ErrEmptyText         = errors.New("tts: text is empty")
	ErrTextTooLong       = errors.New("tts: text exceeds max chars")
	ErrNoProvider        = errors.New("tts: provider is not configured")
	ErrUnavailable       = errors.New("tts: provider is unavailable")
	ErrUnsupportedFormat = errors.New("tts: unsupported audio format")
	ErrCallFailed        = errors.New("tts: synthesis call failed")
	ErrTimeout           = errors.New("tts: synthesis timed out")
	ErrEmptyAudio        = errors.New("tts: provider returned empty audio")
	ErrAudioTooLarge     = errors.New("tts: audio exceeds size limit")
	ErrWrite             = errors.New("tts: write audio file failed")
)

// Request is one speech synthesis input. Format is one of mp3, opus, aac,
// flac or wav; Speed follows the OpenAI range 0.25-4.0.
type Request struct {
	Model  string
	Text   string
	Voice  string
	Format string
	Speed  float64
}

// Audio is raw synthesized audio returned by a Provider.
type Audio struct {
	Data []byte
	MIME string
}

// Provider converts text into audio. *OpenAI implements the OpenAI-compatible
// /audio/speech endpoint.
type Provider interface {
	Synthesize(ctx context.Context, req Request) (Audio, error)
}

// Settings is the runtime snapshot of the tts settings block.
type Settings struct {
	Enabled  bool
	Provider string
	Model    string
	Voice    string
	Format   string
	Speed    float64
	MaxChars int
}

// File describes a synthesized voice file on disk.
type File struct {
	Path     string `json:"path"`
	Filename string `json:"filename"`
	MIME     string `json:"mime"`
	Format   string `json:"format"`
	Size     int64  `json:"size"`
	Cached   bool   `json:"cached"`
}

// FormatInfo maps a response format name to its MIME type and file extension.
func FormatInfo(format string) (mime, ext string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "mp3":
		return "audio/mpeg", ".mp3", true
	case "opus":
		return "audio/ogg", ".opus", true
	case "aac":
		return "audio/aac", ".aac", true
	case "flac":
		return "audio/flac", ".flac", true
	case "wav":
		return "audio/wav", ".wav", true
	default:
		return "", "", false
	}
}

// ValidFormat reports whether format is a supported response format.
func ValidFormat(format string) bool {
	_, _, ok := FormatInfo(format)
	return ok
}
