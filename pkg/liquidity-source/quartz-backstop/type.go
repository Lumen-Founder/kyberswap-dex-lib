package quartzbackstop

import (
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/holiman/uint256"
)

// StaticExtra holds the vault's immutables.
type StaticExtra struct {
	Kind    uint8        `json:"kind"`
	MinFace *uint256.Int `json:"minFace"`
}

// Extra is a snapshot of the vault and of its share token, all read at one block. referenceAssets
// and epochRoom depend on block.timestamp, and so does the share token's totalAssets while
// rewards vest: the simulator prices against the snapshot's block.
type Extra struct {
	// vault
	ReferenceAssets  *uint256.Int `json:"referenceAssets"`
	TotalPendingFace *uint256.Int `json:"totalPendingFace"`
	IdleCash         *uint256.Int `json:"idleCash"`
	EpochRoom        *uint256.Int `json:"epochRoom"`

	// share token (the source)
	ShareTotalAssets *uint256.Int `json:"shareTotalAssets"`
	ShareTotalSupply *uint256.Int `json:"shareTotalSupply"`
	CooldownDuration *uint256.Int `json:"cooldownDuration"`
	// SourceOK is false when a source view reverted or the source's own preview disagreed with
	// the conversion this package reproduces; quoteInstantExit is then not executable.
	SourceOK bool `json:"sourceOK"`
}

// SwapInfo is the face the source fixes for the sale; UpdateBalance books it.
type SwapInfo struct {
	Face *uint256.Int `json:"face"`
}

type vaultInfo struct {
	Share   common.Address
	Asset   common.Address
	Kind    uint8
	MinFace *big.Int
}
