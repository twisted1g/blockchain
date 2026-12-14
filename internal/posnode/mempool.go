package posnode

import (
	"errors"
	"slices"
	"sync"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"

	"github.com/twisted1g/blockchain/internal/pos"
)

const MaxTransactionBytes = 128 << 10

type mempool struct {
	mu           sync.RWMutex
	transactions map[pos.Hash][]byte
	order        []pos.Hash
	bytes        int
}

func newMempool() *mempool { return &mempool{transactions: make(map[pos.Hash][]byte)} }
func (m *mempool) has(hash pos.Hash) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.transactions[hash]
	return ok
}
func (m *mempool) add(data []byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hash := pos.TransactionHash(data)
	if _, ok := m.transactions[hash]; ok {
		return false, nil
	}
	if len(m.order) >= 1024 || m.bytes+len(data) > 8<<20 {
		return false, errors.New("mempool is full")
	}
	m.transactions[hash] = slices.Clone(data)
	m.order = append(m.order, hash)
	m.bytes += len(data)
	return true, nil
}
func (m *mempool) selectTransactions() [][]byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var txs [][]byte
	size := pos.HeaderSize + mldsa65.SignatureSize
	for _, hash := range m.order {
		data := m.transactions[hash]
		if len(txs) == pos.MaxBlockTransactions {
			break
		}
		if size+4+len(data) > pos.MaxBlockBytes {
			continue
		}
		txs = append(txs, slices.Clone(data))
		size += 4 + len(data)
	}
	return txs
}
func (m *mempool) recheck(state *pos.State, included [][]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, data := range included {
		delete(m.transactions, pos.TransactionHash(data))
	}
	h, err := state.PrepareHeight()
	if err != nil {
		return err
	}
	order := m.order[:0]
	m.bytes = 0
	for _, hash := range m.order {
		data, ok := m.transactions[hash]
		if !ok {
			continue
		}
		if h.CheckTransaction(data) != 0 {
			delete(m.transactions, hash)
			continue
		}
		order = append(order, hash)
		m.bytes += len(data)
	}
	m.order = order
	return nil
}
