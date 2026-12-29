package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/web/auth"
)

func (s *Server) registerConfigCRUDRoutes(mux *http.ServeMux) {
	admin := func(h http.HandlerFunc) http.Handler {
		return s.requireCSRF(s.requireRole(auth.RoleAdmin, h))
	}
	mux.Handle("POST /api/v1/config/terminals", admin(s.handleCreateTerminalConfig))
	mux.Handle("PUT /api/v1/config/terminals/{id}", admin(s.handleUpdateTerminalConfig))
	mux.Handle("DELETE /api/v1/config/terminals/{id}", admin(s.handleDeleteTerminalConfig))

	mux.Handle("POST /api/v1/config/doors", admin(s.handleCreateDoorConfig))
	mux.Handle("PUT /api/v1/config/doors/{id}", admin(s.handleUpdateDoorConfig))
	mux.Handle("DELETE /api/v1/config/doors/{id}", admin(s.handleDeleteDoorConfig))

	mux.Handle("POST /api/v1/config/groups", admin(s.handleCreateGroupConfig))
	mux.Handle("PUT /api/v1/config/groups/{id}", admin(s.handleUpdateGroupConfig))
	mux.Handle("DELETE /api/v1/config/groups/{id}", admin(s.handleDeleteGroupConfig))

	mux.Handle("POST /api/v1/config/rules", admin(s.handleCreateRuleConfig))
	mux.Handle("PUT /api/v1/config/rules/{id}", admin(s.handleUpdateRuleConfig))
	mux.Handle("DELETE /api/v1/config/rules/{id}", admin(s.handleDeleteRuleConfig))
}

func writeUpstreamError(w http.ResponseWriter, err error) {
	if apiErr, ok := errors.AsType[*control.APIError](err); ok && apiErr.StatusCode >= http.StatusBadRequest && apiErr.StatusCode < http.StatusInternalServerError {
		writeErrorJSON(w, apiErr.StatusCode, apiErr.Message)
		return
	}
	if apiErr, ok := errors.AsType[*control.APIError](err); ok && apiErr.StatusCode == http.StatusNotImplemented {
		writeErrorJSON(w, http.StatusNotImplemented, apiErr.Message)
		return
	}
	writeErrorJSON(w, http.StatusBadGateway, err.Error())
}

func handleConfigCreate[T any](
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	action string,
	create func(context.Context, T) (control.ReloadResponse, error),
) {
	var body T
	if status, err := decodeStrictJSON(w, r, &body); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	actor := actorFromRequest(r)
	resp, err := create(control.WithActor(r.Context(), actor), body)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), action, "actor", actor, "total", resp.Total)
	writeJSON(w, http.StatusOK, resp)
}

func handleConfigUpdateByStringID[T any](
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	action string,
	update func(context.Context, string, T) (control.ReloadResponse, error),
) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "id is required")
		return
	}
	var body T
	if status, err := decodeStrictJSON(w, r, &body); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	actor := actorFromRequest(r)
	resp, err := update(control.WithActor(r.Context(), actor), id, body)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), action, "actor", actor, "id", id, "total", resp.Total)
	writeJSON(w, http.StatusOK, resp)
}

func handleConfigDeleteByStringID(
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	action string,
	del func(context.Context, string) (control.ReloadResponse, error),
) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "id is required")
		return
	}
	actor := actorFromRequest(r)
	resp, err := del(control.WithActor(r.Context(), actor), id)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), action, "actor", actor, "id", id, "total", resp.Total)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCreateTerminalConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigCreate(s, w, r, "admin created terminal config", s.control.CreateTerminal)
}

func (s *Server) handleUpdateTerminalConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigUpdateByStringID(s, w, r, "admin updated terminal config", s.control.UpdateTerminal)
}

func (s *Server) handleDeleteTerminalConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigDeleteByStringID(s, w, r, "admin deleted terminal config", s.control.DeleteTerminal)
}

func (s *Server) handleCreateDoorConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigCreate(s, w, r, "admin created door config", s.control.CreateDoor)
}

func (s *Server) handleUpdateDoorConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigUpdateByStringID(s, w, r, "admin updated door config", s.control.UpdateDoor)
}

func (s *Server) handleDeleteDoorConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigDeleteByStringID(s, w, r, "admin deleted door config", s.control.DeleteDoor)
}

func (s *Server) handleCreateGroupConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigCreate(s, w, r, "admin created access group config", s.control.CreateAccessGroup)
}

func (s *Server) handleUpdateGroupConfig(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid access group id")
		return
	}
	var body config.AccessGroupConfig
	if status, derr := decodeStrictJSON(w, r, &body); derr != nil {
		writeErrorJSON(w, status, derr.Error())
		return
	}
	actor := actorFromRequest(r)
	resp, err := s.control.UpdateAccessGroup(control.WithActor(r.Context(), actor), id, body)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), "admin updated access group config", "actor", actor, "id", id, "total", resp.Total)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteGroupConfig(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid access group id")
		return
	}
	actor := actorFromRequest(r)
	resp, err := s.control.DeleteAccessGroup(control.WithActor(r.Context(), actor), id)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), "admin deleted access group config", "actor", actor, "id", id, "total", resp.Total)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCreateRuleConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigCreate(s, w, r, "admin created access rule config", s.control.CreateAccessRule)
}

func (s *Server) handleUpdateRuleConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigUpdateByStringID(s, w, r, "admin updated access rule config", s.control.UpdateAccessRule)
}

func (s *Server) handleDeleteRuleConfig(w http.ResponseWriter, r *http.Request) {
	handleConfigDeleteByStringID(s, w, r, "admin deleted access rule config", s.control.DeleteAccessRule)
}
