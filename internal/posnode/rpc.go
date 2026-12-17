package posnode

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/twisted1g/blockchain/internal/ledger"
	"github.com/twisted1g/blockchain/internal/pos"
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func rpcError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
func parseHash(text string) (pos.Hash, error) {
	var hash pos.Hash
	if len(text) != 64 {
		return hash, errors.New("hash must contain 64 hex digits")
	}
	_, err := hex.Decode(hash[:], []byte(text))
	return hash, err
}

func transactionResponse(record pos.TransactionRecord, withBytes bool) TransactionResponse {
	status := "confirmed"
	if record.Result.Code != 0 {
		status = "failed"
	}
	response := TransactionResponse{Hash: hex.EncodeToString(record.Hash[:]), Status: status, Height: record.Height, Index: record.Index, Code: uint32(record.Result.Code), Log: record.Result.Code.String()}
	if withBytes {
		response.Bytes = record.Bytes
	}
	return response
}

func (n *Node) rpcHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		status, err := n.status()
		if err != nil {
			rpcError(w, 503, err)
			return
		}
		code := 200
		if status.Height == 0 || status.CatchingUp {
			code = 503
		}
		writeJSON(w, code, map[string]string{"status": http.StatusText(code)})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		status, err := n.status()
		if err != nil {
			rpcError(w, 503, err)
			return
		}
		writeJSON(w, 200, status)
	})
	mux.HandleFunc("GET /diagnostics", func(w http.ResponseWriter, r *http.Request) {
		result, err := n.diagnostics()
		if err != nil {
			rpcError(w, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("GET /accounts/{address}", func(w http.ResponseWriter, r *http.Request) {
		address, err := ledger.ParseAddress(r.PathValue("address"))
		if err != nil {
			rpcError(w, 400, err)
			return
		}
		state, _, err := n.store.View()
		if err != nil {
			rpcError(w, 503, err)
			return
		}
		account := state.Account(address)
		writeJSON(w, 200, AccountResponse{Address: address.String(), Balance: account.Balance, Nonce: account.Nonce, Height: state.Height()})
	})
	mux.HandleFunc("GET /validators", func(w http.ResponseWriter, r *http.Request) {
		state, _, err := n.store.View()
		if err != nil {
			rpcError(w, 503, err)
			return
		}
		h, err := state.PrepareHeight()
		if err != nil {
			rpcError(w, 503, err)
			return
		}
		var items []ValidatorInfo
		for id, record := range state.Registry() {
			power := int64(0)
			if v, ok := h.Validators().Lookup(id); ok {
				power = v.Stake
			}
			items = append(items, ValidatorInfo{ID: hex.EncodeToString(id[:]), PublicKey: hex.EncodeToString(record.PublicKey[:]), Owner: record.Owner.String(), ActiveStake: record.ActiveStake, VotingPower: power, PendingKind: record.PendingKind, PendingAmount: record.PendingAmount, ActivationHeight: record.ActivationHeight})
		}
		slices.SortFunc(items, func(a, b ValidatorInfo) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			return 0
		})
		writeJSON(w, 200, struct {
			ChainID         string          `json:"chain_id"`
			NetworkID       string          `json:"network_id"`
			Height          int64           `json:"height,string"`
			EffectiveHeight int64           `json:"effective_height,string"`
			Items           []ValidatorInfo `json:"items"`
		}{state.ChainID(), fmt.Sprintf("%x", state.NetworkID()), state.Height(), h.Height(), items})
	})
	mux.HandleFunc("POST /transactions", func(w http.ResponseWriter, r *http.Request) {
		typeBytes, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || typeBytes != "application/json" {
			rpcError(w, 415, errors.New("Content-Type must be application/json"))
			return
		}
		body := http.MaxBytesReader(w, r.Body, 192<<10)
		defer body.Close()
		decoder := json.NewDecoder(body)
		decoder.DisallowUnknownFields()
		var request struct {
			Bytes []byte `json:"bytes"`
		}
		if err := decoder.Decode(&request); err != nil {
			rpcError(w, 400, err)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			rpcError(w, 400, errors.New("trailing transaction JSON"))
			return
		}
		result, err := n.Submit(r.Context(), request.Bytes)
		if result.Code != 0 {
			writeJSON(w, 422, result)
			return
		}
		if err != nil {
			rpcError(w, 503, err)
			return
		}
		code := 202
		if result.Height > 0 {
			code = 200
		}
		writeJSON(w, code, result)
	})
	mux.HandleFunc("GET /transactions/{hash}", func(w http.ResponseWriter, r *http.Request) {
		hash, err := parseHash(r.PathValue("hash"))
		if err != nil {
			rpcError(w, 400, err)
			return
		}
		record, err := n.store.FindTransaction(r.Context(), hash)
		if err == nil {
			writeJSON(w, 200, transactionResponse(record, true))
			return
		}
		if !errors.Is(err, pos.ErrNotFound) {
			rpcError(w, 503, err)
			return
		}
		if n.pool.has(hash) {
			writeJSON(w, 202, TransactionResponse{Hash: hex.EncodeToString(hash[:]), Status: "pending", Log: "accepted"})
			return
		}
		rpcError(w, 404, pos.ErrNotFound)
	})
	mux.HandleFunc("GET /blocks/{height}", func(w http.ResponseWriter, r *http.Request) {
		height, err := strconv.ParseInt(r.PathValue("height"), 10, 64)
		if err != nil || height <= 0 {
			rpcError(w, 400, errors.New("invalid block height"))
			return
		}
		record, err := n.store.Block(r.Context(), height)
		if err != nil {
			code := 503
			if errors.Is(err, pos.ErrNotFound) {
				code = 404
			}
			rpcError(w, code, err)
			return
		}
		h := record.Block.Header
		id, _ := h.ID()
		transactions := make([]TransactionResponse, len(record.Results))
		for i, result := range record.Results {
			transactions[i] = transactionResponse(pos.TransactionRecord{TransactionPosition: pos.TransactionPosition{Height: height, Index: uint32(i)}, Hash: pos.TransactionHash(record.Block.Transactions[i]), Bytes: record.Block.Transactions[i], Result: result}, true)
		}
		writeJSON(w, 200, struct {
			Height       int64                 `json:"height,string"`
			Hash         string                `json:"hash"`
			Parent       string                `json:"parent"`
			Proposer     string                `json:"proposer"`
			OriginRound  uint32                `json:"origin_round"`
			Time         string                `json:"time"`
			AppHash      string                `json:"app_hash"`
			Root         string                `json:"tx_root"`
			Transactions []TransactionResponse `json:"transactions"`
		}{height, hex.EncodeToString(id[:]), hex.EncodeToString(h.ParentID[:]), hex.EncodeToString(h.AuthorID[:]), h.OriginRound, time.UnixMilli(h.TimeUnixMS).UTC().Format(time.RFC3339Nano), hex.EncodeToString(h.AppHash[:]), hex.EncodeToString(h.TxRoot[:]), transactions})
	})
	mux.HandleFunc("GET /blocks/{height}/proof/{index}", func(w http.ResponseWriter, r *http.Request) {
		height, err := strconv.ParseInt(r.PathValue("height"), 10, 64)
		index, indexErr := strconv.ParseUint(r.PathValue("index"), 10, 32)
		if err != nil || indexErr != nil || height <= 0 {
			rpcError(w, 400, errors.New("invalid proof position"))
			return
		}
		record, err := n.store.Block(r.Context(), height)
		if err != nil {
			rpcError(w, 404, err)
			return
		}
		if index >= uint64(len(record.Block.Transactions)) {
			rpcError(w, 404, pos.ErrNotFound)
			return
		}
		proof, err := pos.BuildTransactionProof(record.Block.Transactions, uint32(index))
		if err != nil {
			rpcError(w, 400, err)
			return
		}
		header, _ := record.Block.Header.MarshalBinary()
		data, _ := proof.MarshalBinary()
		writeJSON(w, 200, ProofResponse{Header: header, Proof: data, Transaction: record.Block.Transactions[index]})
	})
	mux.HandleFunc("GET /accounts/{address}/transfers", func(w http.ResponseWriter, r *http.Request) {
		address, err := ledger.ParseAddress(r.PathValue("address"))
		if err != nil {
			rpcError(w, 400, err)
			return
		}
		query := r.URL.Query()
		snapshot, e1 := strconv.ParseInt(query.Get("snapshot"), 10, 64)
		offset, e2 := strconv.Atoi(query.Get("offset"))
		limit, e3 := strconv.Atoi(query.Get("limit"))
		if e1 != nil || e2 != nil || e3 != nil {
			rpcError(w, 400, errors.New("invalid transfer range"))
			return
		}
		items, err := n.store.Transfers(r.Context(), address, query.Get("direction"), snapshot, offset, limit)
		if err != nil {
			rpcError(w, 400, err)
			return
		}
		result := make([]TransactionResponse, len(items))
		for i, item := range items {
			result[i] = transactionResponse(item, true)
		}
		writeJSON(w, 200, result)
	})
	mux.HandleFunc("GET /accounts/{address}/transactions", func(w http.ResponseWriter, r *http.Request) {
		address, err := ledger.ParseAddress(r.PathValue("address"))
		if err != nil {
			rpcError(w, 400, err)
			return
		}
		limit := 20
		if text := r.URL.Query().Get("limit"); text != "" {
			limit, err = strconv.Atoi(text)
			if err != nil {
				rpcError(w, 400, err)
				return
			}
		}
		snapshot := int64(0)
		if text := r.URL.Query().Get("snapshot"); text != "" {
			snapshot, err = strconv.ParseInt(text, 10, 64)
			if err != nil {
				rpcError(w, 400, err)
				return
			}
		}
		var before *pos.TransactionPosition
		if text := r.URL.Query().Get("before_height"); text != "" {
			height, e := strconv.ParseInt(text, 10, 64)
			index, e2 := strconv.ParseUint(r.URL.Query().Get("before_index"), 10, 32)
			if e != nil || e2 != nil {
				rpcError(w, 400, errors.New("invalid history position"))
				return
			}
			before = &pos.TransactionPosition{Height: height, Index: uint32(index)}
		}
		page, err := n.store.History(r.Context(), address, limit, snapshot, before)
		if err != nil {
			rpcError(w, 400, err)
			return
		}
		items := make([]TransactionResponse, len(page.Items))
		for i, item := range page.Items {
			items[i] = transactionResponse(item, false)
		}
		type position struct {
			Height int64  `json:"height,string"`
			Index  uint32 `json:"index"`
		}
		var next *position
		if page.Next != nil {
			next = &position{page.Next.Height, page.Next.Index}
		}
		writeJSON(w, 200, struct {
			Items    []TransactionResponse `json:"items"`
			Snapshot int64                 `json:"snapshot_height,string"`
			Next     *position             `json:"next"`
		}{items, page.SnapshotHeight, next})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			rpcError(w, 403, errors.New("operator RPC does not accept browser origins"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}
