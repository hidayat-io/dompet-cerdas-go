package db

import (
	"context"
	"testing"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/firestoretest"
)

func TestPing(t *testing.T) {
	client := firestoretest.New(t, nil)
	fb := &Firebase{Firestore: client}

	if err := fb.Ping(context.Background()); err != nil {
		t.Errorf("reachable, empty project: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fb.Ping(ctx); err == nil {
		t.Error("a failed call must be reported")
	}
}
