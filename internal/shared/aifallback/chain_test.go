package aifallback

import (
	"context"
	"errors"
	"testing"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/antigravity"
	"github.com/mthidayat/dompet-cerdas-go/internal/shared/gemini"
)

// The real clients must fit the chain, or main.go silently loses a feature.
var (
	_ Model = (*antigravity.Client)(nil)
	_ Model = (*gemini.Client)(nil)
)

type fake struct {
	Model
	calls int
	text  string
	err   error
}

func (f *fake) TranscribeAudio(context.Context, []byte, string) (string, error) {
	f.calls++
	return f.text, f.err
}

func TestChain(t *testing.T) {
	quota := errors.New("429 quota exceeded")
	tests := []struct {
		name          string
		first, second fake
		want          string
		wantErr       error
		secondCalls   int
	}{
		{name: "first answers", first: fake{text: "a"}, second: fake{text: "b"}, want: "a"},
		{name: "second takes over", first: fake{err: quota}, second: fake{text: "b"}, want: "b", secondCalls: 1},
		{name: "both fail", first: fake{err: quota}, second: fake{err: errors.New("x")}, wantErr: quota, secondCalls: 1},
		{name: "no transaction is an answer", first: fake{err: gemini.ErrNoTransaction}, second: fake{text: "b"}, wantErr: gemini.ErrNoTransaction},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Chain{{"1", &tt.first}, {"2", &tt.second}}.TranscribeAudio(context.Background(), nil, "")
			if got != tt.want || !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Errorf("got %q, %v", got, err)
			}
			if tt.second.calls != tt.secondCalls {
				t.Errorf("second model called %d times, want %d", tt.second.calls, tt.secondCalls)
			}
		})
	}
}
