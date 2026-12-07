package wallet

// Request envelopes, as the mock servers in these tests decode them.

type xmrWalletTransferShell struct {
	Jsonrpc string            `json:"jsonrpc"`
	Id      string            `json:"id"`
	Method  string            `json:"method"`
	Params  XMRWalletTransfer `json:"params"`
}

type getTransferByTxidShell struct {
	Jsonrpc string                         `json:"jsonrpc"`
	Id      string                         `json:"id"`
	Method  string                         `json:"method"`
	Params  getTransferByTxidRequestParams `json:"params"`
}

type getTransfersShell struct {
	Jsonrpc string             `json:"jsonrpc"`
	Id      string             `json:"id"`
	Method  string             `json:"method"`
	Params  GetTransfersParams `json:"params"`
}
