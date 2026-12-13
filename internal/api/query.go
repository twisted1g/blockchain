package api

// BalancePath returns a JSON account for a raw 32-byte address.
const BalancePath = "/balance"

const (
	TransferEvent     = "transfer"
	TransferSender    = "sender"
	TransferRecipient = "recipient"
)
