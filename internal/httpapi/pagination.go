package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/twisted1g/blockchain/internal/api"
	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

type cursor struct {
	Version       int    `json:"v"`
	Kind          string `json:"kind"`
	ChainID       string `json:"chain_id"`
	Address       string `json:"address,omitempty"`
	Height        int64  `json:"height"`
	NextHeight    int64  `json:"next_height,omitempty"`
	Sender        int    `json:"sender,omitempty"`
	Recipient     int    `json:"recipient,omitempty"`
	SenderDone    bool   `json:"sender_done,omitempty"`
	RecipientDone bool   `json:"recipient_done,omitempty"`
}

func encodeCursor(value cursor) string {
	data, _ := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(data)
}

func pageRequest(r *http.Request, kind, address string) (int, cursor, error) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			return 0, cursor{}, errors.New("limit must be between 1 and 100")
		}
		limit = parsed
	}
	value := cursor{Version: 1, Kind: kind, Address: address}
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		if len(raw) > 4096 {
			return 0, cursor{}, errors.New("invalid cursor")
		}
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil {
			return 0, cursor{}, errors.New("invalid cursor")
		}
		var decoded cursor
		if err := json.Unmarshal(data, &decoded); err != nil {
			return 0, cursor{}, errors.New("invalid cursor")
		}
		value = decoded
		if value.Version != 1 || value.Kind != kind || value.Address != address || value.ChainID == "" || value.Height < 1 || value.NextHeight < 0 || value.NextHeight > value.Height || value.Sender < 0 || value.Recipient < 0 || value.Sender > math.MaxInt-101 || value.Recipient > math.MaxInt-101 {
			return 0, cursor{}, errors.New("invalid cursor")
		}
		if kind == "blocks" && value.NextHeight == 0 {
			return 0, cursor{}, errors.New("invalid cursor")
		}
	}
	return limit, value, nil
}

func (s *Server) blocks(w http.ResponseWriter, r *http.Request) {
	limit, page, err := pageRequest(r, "blocks", "")
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	status, err := s.backend.Status(r.Context())
	if err != nil {
		backendError(w, err)
		return
	}
	if page.ChainID != "" && page.ChainID != status.ChainID {
		fail(w, http.StatusBadRequest, "invalid_cursor", "cursor belongs to another chain")
		return
	}
	if page.ChainID == "" {
		page.ChainID = status.ChainID
		page.Height = status.Height
		page.NextHeight = status.Height
	}
	items := make([]rpcclient.Block, 0, limit)
	firstHeight := max(1, status.EarliestHeight)
	for len(items) < limit && page.NextHeight >= firstHeight {
		block, err := s.backend.Block(r.Context(), page.NextHeight)
		if err != nil {
			backendError(w, err)
			return
		}
		items = append(items, block)
		page.NextHeight--
	}
	next := ""
	if page.NextHeight >= firstHeight {
		next = encodeCursor(page)
	}
	respond(w, http.StatusOK, struct {
		Items  []rpcclient.Block `json:"items"`
		Height int64             `json:"snapshot_height,string"`
		Next   string            `json:"next_cursor"`
	}{items, page.Height, next})
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	address, err := ledger.ParseAddress(r.PathValue("address"))
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_address", err.Error())
		return
	}
	limit, page, err := pageRequest(r, "history", address.String())
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	status, err := s.backend.Status(r.Context())
	if err != nil {
		backendError(w, err)
		return
	}
	if page.ChainID != "" && page.ChainID != status.ChainID {
		fail(w, http.StatusBadRequest, "invalid_cursor", "cursor belongs to another chain")
		return
	}
	height, err := s.backend.IndexedHeight(r.Context(), status.Height)
	if err != nil {
		backendError(w, err)
		return
	}
	if page.ChainID == "" {
		page.ChainID = status.ChainID
		page.Height = height
	}
	if height < page.Height {
		backendError(w, rpcclient.ErrIndexNotReady)
		return
	}
	var sent, received []rpcclient.Transaction
	if !page.SenderDone {
		sent, err = s.backend.Transfers(r.Context(), address, api.TransferSender, page.Height, page.Sender, limit+1)
		if err != nil {
			backendError(w, err)
			return
		}
	}
	if !page.RecipientDone {
		received, err = s.backend.Transfers(r.Context(), address, api.TransferRecipient, page.Height, page.Recipient, limit+1)
		if err != nil {
			backendError(w, err)
			return
		}
	}
	items := make([]transactionResponse, 0, limit)
	i, j := 0, 0
	for len(items) < limit && (i < len(sent) || j < len(received)) {
		var tx rpcclient.Transaction
		switch {
		case i < len(sent) && j < len(received) && sent[i].Height == received[j].Height && sent[i].Index == received[j].Index:
			tx = sent[i]
			i++
			j++
		case j == len(received) || i < len(sent) && newer(sent[i], received[j]):
			tx = sent[i]
			i++
		default:
			tx = received[j]
			j++
		}
		items = append(items, transactionResponse{Transaction: tx, Status: tx.Status()})
	}
	page.Sender += i
	page.Recipient += j
	page.SenderDone = page.SenderDone || i == len(sent)
	page.RecipientDone = page.RecipientDone || j == len(received)
	next := ""
	if !page.SenderDone || !page.RecipientDone {
		next = encodeCursor(page)
	}
	respond(w, http.StatusOK, struct {
		Items  []transactionResponse `json:"items"`
		Height int64                 `json:"snapshot_height,string"`
		Next   string                `json:"next_cursor"`
	}{items, page.Height, next})
}

func newer(a, b rpcclient.Transaction) bool {
	return a.Height > b.Height || a.Height == b.Height && a.Index > b.Index
}
