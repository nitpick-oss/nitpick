package access

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/notify"
)

// NotificationConfig connects the outbound webhook dispatcher to the admin API.
type NotificationConfig struct {
	Dispatcher *notify.Dispatcher
	PublicURL  string
}

// WithNotifications enables the /v1/admin/notifications/* endpoints.
func (c *Component) WithNotifications(cfg NotificationConfig) *Component {
	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	c.notify = &cfg
	return c
}

func (c *Component) requireNotifications(w http.ResponseWriter) (*NotificationConfig, bool) {
	if c.notify == nil || c.notify.Dispatcher == nil {
		fail(w, http.StatusNotFound, "notifications are not configured on this server")
		return nil, false
	}
	return c.notify, true
}

func (c *Component) notifyTargetsList(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireNotifications(w)
	if !ok {
		return
	}
	targets, err := cfg.Dispatcher.Store().ListTargets(r.Context())
	if err != nil {
		c.store.fail("list notification targets", err)
		fail(w, http.StatusInternalServerError, "could not read notification targets")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"targets":    targets,
		"formats":    notify.Formats,
		"events":     notify.SubscribableEvents,
		"has_sealer": cfg.Dispatcher.Store().HasSealer(),
	})
}

func (c *Component) notifyTargetCreate(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireNotifications(w)
	if !ok {
		return
	}
	var req notify.TargetInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the request body is not valid JSON")
		return
	}
	by := actor(r)
	created, err := cfg.Dispatcher.Store().CreateTarget(r.Context(), req, by)
	switch {
	case errors.Is(err, notify.ErrInvalid):
		fail(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, notify.ErrDuplicateName):
		fail(w, http.StatusConflict, "a notification target with that name already exists")
		return
	case err != nil:
		c.store.fail("create notification target", err)
		fail(w, http.StatusInternalServerError, "could not create notification target")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{
		Actor:   by,
		Action:  "notification.create",
		Target:  created.Name,
		Outcome: "ok",
		Detail:  created.Format,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"target": created})
}

func (c *Component) notifyTargetUpdate(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireNotifications(w)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "invalid notification target id")
		return
	}
	var req notify.TargetInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the request body is not valid JSON")
		return
	}
	updated, err := cfg.Dispatcher.Store().UpdateTarget(r.Context(), uint(id), req)
	switch {
	case errors.Is(err, notify.ErrNotFound):
		fail(w, http.StatusNotFound, "no such notification target")
		return
	case errors.Is(err, notify.ErrInvalid):
		fail(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, notify.ErrDuplicateName):
		fail(w, http.StatusConflict, "a notification target with that name already exists")
		return
	case err != nil:
		c.store.fail("update notification target", err)
		fail(w, http.StatusInternalServerError, "could not update notification target")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{
		Actor:   actor(r),
		Action:  "notification.update",
		Target:  updated.Name,
		Outcome: "ok",
	})
	writeJSON(w, http.StatusOK, map[string]any{"target": updated})
}

func (c *Component) notifyTargetDelete(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireNotifications(w)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "invalid notification target id")
		return
	}
	if err := cfg.Dispatcher.Store().DeleteTarget(r.Context(), uint(id)); err != nil {
		if errors.Is(err, notify.ErrNotFound) {
			fail(w, http.StatusNotFound, "no such notification target")
			return
		}
		c.store.fail("delete notification target", err)
		fail(w, http.StatusInternalServerError, "could not delete notification target")
		return
	}
	c.store.Record(r.Context(), server.AuditEvent{
		Actor:   actor(r),
		Action:  "notification.delete",
		Target:  strconv.FormatUint(id, 10),
		Outcome: "ok",
	})
	w.WriteHeader(http.StatusNoContent)
}

func (c *Component) notifyTargetTest(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireNotifications(w)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		fail(w, http.StatusBadRequest, "invalid notification target id")
		return
	}
	del, err := cfg.Dispatcher.SendTest(r.Context(), uint(id), cfg.PublicURL)
	if errors.Is(err, notify.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such notification target")
		return
	}
	if err != nil {
		c.store.fail("send test notification", err)
		fail(w, http.StatusInternalServerError, "could not send test notification")
		return
	}
	outcome := "ok"
	if !del.OK {
		outcome = "failed"
	}
	c.store.Record(r.Context(), server.AuditEvent{
		Actor:   actor(r),
		Action:  "notification.test",
		Target:  del.TargetName,
		Outcome: outcome,
		Detail:  del.Error,
	})
	writeJSON(w, http.StatusOK, map[string]any{"delivery": del})
}

func (c *Component) notifyDeliveriesList(w http.ResponseWriter, r *http.Request) {
	cfg, ok := c.requireNotifications(w)
	if !ok {
		return
	}
	var targetID uint
	if raw := strings.TrimSpace(r.URL.Query().Get("target_id")); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			fail(w, http.StatusBadRequest, "invalid target_id")
			return
		}
		targetID = uint(v)
	}
	deliveries, err := cfg.Dispatcher.Store().ListDeliveries(r.Context(), targetID, 50)
	if err != nil {
		c.store.fail("list notification deliveries", err)
		fail(w, http.StatusInternalServerError, "could not read notification deliveries")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": deliveries})
}
