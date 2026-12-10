package quartzbackstop

import (
	"errors"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/valueobject"
)

const (
	DexType = valueobject.ExchangeQuartzBackstop

	// SourceKind of the vault: the share token is a cooldown vault (previewRedeem) or an Axis-style
	// async vault (convertToAssets).
	kindCooldown uint8 = 0
	kindAxis     uint8 = 1

	// vaultOf(which) reverts past the last queue; the lister asks for this many.
	maxQueues = 8

	// instantExit on a mainnet fork, a later sale, without the 21k transaction base: strUSD at most
	// 551,512 and sENA 530,174 whole-transaction gas, Axis sUSDx 891,106. The first sale of a
	// vault costs about 120k-140k more (fresh storage).
	gasCooldown = 531_000
	gasAxis     = 871_000
)

var (
	ErrInvalidConfig     = errors.New("quartz-backstop: invalid config")
	ErrInvalidPool       = errors.New("quartz-backstop: invalid pool")
	ErrInvalidState      = errors.New("quartz-backstop: invalid state")
	ErrUnsupportedSwap   = errors.New("quartz-backstop: only share token -> payout asset is supported")
	ErrZeroAmount        = errors.New("quartz-backstop: zero amount")
	ErrSourceUnavailable = errors.New("quartz-backstop: source gave no usable quote")
	ErrNoLiquidity       = errors.New("quartz-backstop: no seasoned deposits")
	ErrFaceTooSmall      = errors.New("quartz-backstop: face below MIN_FACE")
	ErrFaceTooLarge      = errors.New("quartz-backstop: face above uint128")
	ErrTenor             = errors.New("quartz-backstop: cooldown is zero or above MAX_TENOR")
	ErrUtilizationCap    = errors.New("quartz-backstop: utilization cap")
	ErrDiscountTooLarge  = errors.New("quartz-backstop: discount reaches face")
	ErrSingleBuyCap      = errors.New("quartz-backstop: single-buy cap")
	ErrEpochCap          = errors.New("quartz-backstop: epoch cap")
	ErrInsufficientIdle  = errors.New("quartz-backstop: insufficient idle cash")
	ErrOverflow          = errors.New("quartz-backstop: arithmetic overflow")
)
