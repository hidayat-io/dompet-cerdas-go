package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mthidayat/dompet-cerdas-go/internal/shared/response"
)

// HandleWebhook accepts a Telegram update and claims it exactly once.
func (h *Handler) HandleWebhook(c *gin.Context) {
	if h.webhookSecret != "" && c.Query("token") != h.webhookSecret {
		response.Unauthorized(c, "Token webhook tidak valid.")
		return
	}

	var update map[string]interface{}
	if err := c.ShouldBindJSON(&update); err != nil {
		slog.Warn("telegram webhook: malformed payload", "error", err)
		c.String(http.StatusOK, "OK")
		return
	}

	updateID, ok := extractUpdateID(update)
	if !ok {
		slog.Warn("telegram webhook: missing update_id")
		c.String(http.StatusOK, "OK")
		return
	}

	docRef := h.db.Collection("telegram_processed_updates").Doc(strconv.FormatInt(updateID, 10))

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	_, err := docRef.Create(ctx, map[string]interface{}{
		"updateId":  updateID,
		"status":    "processing",
		"createdAt": time.Now(),
	})
	if err != nil {
		if status.Code(err) == codes.AlreadyExists {
			slog.Info("telegram webhook: duplicate update ignored", "updateId", updateID)
			c.String(http.StatusOK, "OK")
			return
		}
		slog.Error("telegram webhook: failed to claim update", "updateId", updateID, "error", err)
		// Not claimed means not processed: a non-2xx makes Telegram send it again.
		c.String(http.StatusServiceUnavailable, "RETRY")
		return
	}

	// Telegram gets its answer right away; the work continues in the background.
	h.updates.Go(func() { h.processClaimedUpdate(updateID, update, docRef) })

	c.String(http.StatusOK, "OK")
}

// updateTimeout bounds one update, including AI calls and downloads.
const updateTimeout = 3 * time.Minute

func (h *Handler) processClaimedUpdate(updateID int64, update map[string]interface{}, ref *firestore.DocumentRef) {
	ctx, cancel := context.WithTimeout(context.Background(), updateTimeout)
	defer cancel()

	result := map[string]interface{}{"status": "processed"}
	if err := runRecovered(func() error { return h.ProcessBotUpdate(ctx, update) }); err != nil {
		result["status"] = "failed"
		result["error"] = err.Error()
		slog.Error("telegram bot processing failed", "updateId", updateID, "error", err)
	}
	result["processedAt"] = time.Now()

	markCtx, markCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer markCancel()
	if _, err := ref.Set(markCtx, result, firestore.MergeAll); err != nil {
		slog.Warn("telegram webhook: failed to mark update", "updateId", updateID, "error", err)
	}
}

// runRecovered turns a panic into an error. Outside a request the HTTP recovery
// middleware does not apply, so one bad message would take down the whole API.
func runRecovered(work func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("telegram update panicked", "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return work()
}

func extractUpdateID(update map[string]interface{}) (int64, bool) {
	raw, exists := update["update_id"]
	if !exists {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	}
	return 0, false
}
