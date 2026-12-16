package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/nodeapi"
	"github.com/twisted1g/blockchain/internal/pos"
)

type Backend = nodeapi.Backend

type Server struct {
	backend Backend
	timeout time.Duration
	origins map[string]bool
}

func New(backend Backend, timeout time.Duration, origins []string) http.Handler {
	s := &Server{backend: backend, timeout: timeout, origins: make(map[string]bool)}
	for _, origin := range origins {
		if origin != "" {
			s.origins[origin] = true
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /api/v1/status", s.status)
	mux.HandleFunc("GET /api/v1/topology", s.topology)
	mux.HandleFunc("GET /api/v1/staking", s.staking)
	mux.HandleFunc("GET /api/v1/accounts/{address}", s.account)
	mux.HandleFunc("GET /api/v1/accounts/{address}/transactions", s.history)
	mux.HandleFunc("POST /api/v1/transactions", s.broadcast)
	mux.HandleFunc("GET /api/v1/transactions/{hash}", s.transaction)
	mux.HandleFunc("GET /api/v1/blocks", s.blocks)
	mux.HandleFunc("GET /api/v1/blocks/{height}", s.block)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			probe := r.Clone(r.Context())
			probe.Method = method
			if _, pattern := mux.Handler(probe); pattern != "/" && pattern != "" {
				allow := method
				if method == http.MethodGet {
					allow = "GET, HEAD"
				}
				w.Header().Set("Allow", allow)
				fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "method is not allowed")
				return
			}
		}
		fail(w, http.StatusNotFound, "not_found", "route not found")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" {
			if !s.origins[origin] {
				fail(w, http.StatusForbidden, "origin_not_allowed", "origin is not allowed")
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			if r.Method == http.MethodOptions {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func respond(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, code, message string) {
	respond(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func backendError(w http.ResponseWriter, err error) {
	var timeout net.Error
	switch {
	case errors.Is(err, nodeapi.ErrNotFound):
		fail(w, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, nodeapi.ErrIndexNotReady):
		fail(w, http.StatusServiceUnavailable, "index_not_ready", "transaction index is not ready; retry the request")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		fail(w, http.StatusGatewayTimeout, "upstream_timeout", "node request timed out")
	default:
		fail(w, http.StatusServiceUnavailable, "upstream_unavailable", "node request failed")
	}
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	status, err := s.backend.Status(r.Context())
	if err != nil {
		backendError(w, err)
		return
	}
	if status.Height == 0 || status.CatchingUp {
		fail(w, http.StatusServiceUnavailable, "node_not_ready", "node is not ready")
		return
	}
	respond(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	status, err := s.backend.Status(r.Context())
	if err != nil {
		backendError(w, err)
		return
	}
	respond(w, http.StatusOK, status)
}

func (s *Server) topology(w http.ResponseWriter, r *http.Request) {
	backend, ok := s.backend.(nodeapi.TopologyBackend)
	if !ok {
		fail(w, http.StatusNotImplemented, "topology_unavailable", "topology requires the PoS backend")
		return
	}
	snapshot, err := backend.Topology(r.Context())
	if err != nil {
		backendError(w, err)
		return
	}
	respond(w, http.StatusOK, snapshot)
}

func (s *Server) account(w http.ResponseWriter, r *http.Request) {
	address, err := ledger.ParseAddress(r.PathValue("address"))
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_address", err.Error())
		return
	}
	account, height, err := s.backend.Account(r.Context(), address)
	if err != nil {
		backendError(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]string{
		"address": address.String(), "balance": strconv.FormatInt(account.Balance, 10),
		"nonce": strconv.FormatInt(account.Nonce, 10), "height": strconv.FormatInt(height, 10),
	})
}

type transactionResponse struct {
	nodeapi.Transaction
	Status string `json:"status"`
}

func (s *Server) transaction(w http.ResponseWriter, r *http.Request) {
	hash, err := nodeapi.ParseTxHash(r.PathValue("hash"))
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_hash", "hash must contain 64 hexadecimal digits")
		return
	}
	tx, err := s.backend.Transaction(r.Context(), hash)
	if err != nil {
		backendError(w, err)
		return
	}
	respond(w, http.StatusOK, transactionResponse{Transaction: tx, Status: tx.Status()})
}

func (s *Server) broadcast(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128*1024)
	var body struct {
		Bytes string `json:"bytes"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&body)
	if err == nil {
		var extra any
		if trailing := decoder.Decode(&extra); trailing != io.EOF {
			err = trailing
			if err == nil {
				err = errors.New("expected one JSON object")
			}
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body is too large")
			return
		}
		fail(w, http.StatusBadRequest, "invalid_json", "expected an object containing only bytes")
		return
	}
	data, err := base64.StdEncoding.Strict().DecodeString(body.Bytes)
	if err != nil || len(data) == 0 {
		fail(w, http.StatusBadRequest, "invalid_bytes", "bytes must be a nonempty base64 string")
		return
	}
	if _, err := ledger.DecodeTransaction(data); err != nil {
		if _, stakeErr := pos.ParseStakeTransaction(data); stakeErr != nil {
			fail(w, http.StatusBadRequest, "invalid_transaction", "invalid transaction encoding")
			return
		}
		if _, ok := s.backend.(nodeapi.StakingBackend); !ok {
			fail(w, http.StatusBadRequest, "unsupported_transaction", "backend does not support staking")
			return
		}
	}
	result, err := s.backend.Broadcast(r.Context(), data)
	if err != nil {
		respond(w, http.StatusAccepted, map[string]string{"hash": nodeapi.HashTransaction(data), "status": "unknown"})
		return
	}
	status := http.StatusOK
	if result.Code != 0 {
		status = http.StatusUnprocessableEntity
	}
	respond(w, status, struct {
		nodeapi.TxResult
		Status string `json:"status"`
	}{result, result.Status()})
}

func (s *Server) staking(w http.ResponseWriter, r *http.Request) {
	backend, ok := s.backend.(nodeapi.StakingBackend)
	if !ok {
		fail(w, http.StatusNotImplemented, "staking_unavailable", "backend does not support staking")
		return
	}
	state, err := backend.Staking(r.Context())
	if err != nil {
		backendError(w, err)
		return
	}
	respond(w, http.StatusOK, state)
}

func (s *Server) block(w http.ResponseWriter, r *http.Request) {
	height, err := strconv.ParseInt(r.PathValue("height"), 10, 64)
	if err != nil || height < 1 {
		fail(w, http.StatusBadRequest, "invalid_height", "height must be a positive int64")
		return
	}
	block, err := s.backend.Block(r.Context(), height)
	if err != nil {
		backendError(w, err)
		return
	}
	respond(w, http.StatusOK, block)
}
