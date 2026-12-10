package quartzbackstop

import (
	"math/big"

	"github.com/goccy/go-json"
	"github.com/holiman/uint256"
	"github.com/samber/lo"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/big256"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/bignumber"
)

// PoolSimulator prices QuartzBackstopVault.instantExit: Tokens[0] is the share token, Tokens[1]
// the payout asset, and only that direction exists. It reproduces quoteInstantExit on the
// tracked snapshot to the wei.
type PoolSimulator struct {
	pool.Pool
	Extra
	Kind    uint8
	MinFace *uint256.Int
	Gas     int64
}

var _ = pool.RegisterFactory(DexType, NewPoolSimulator)

func NewPoolSimulator(params pool.FactoryParams) (*PoolSimulator, error) {
	p := params.EntityPool
	if len(p.Tokens) != 2 || p.Tokens[0] == nil || p.Tokens[1] == nil {
		return nil, ErrInvalidPool
	}
	var staticExtra StaticExtra
	if err := json.Unmarshal([]byte(p.StaticExtra), &staticExtra); err != nil {
		return nil, err
	}
	if staticExtra.MinFace == nil || staticExtra.MinFace.IsZero() ||
		(staticExtra.Kind != kindCooldown && staticExtra.Kind != kindAxis) {
		return nil, ErrInvalidPool
	}
	var extra Extra
	if err := json.Unmarshal([]byte(p.Extra), &extra); err != nil {
		return nil, err
	}
	// A listed pool that was never tracked has no state: it quotes nothing.
	for _, field := range []**uint256.Int{&extra.ReferenceAssets, &extra.TotalPendingFace, &extra.IdleCash,
		&extra.EpochRoom, &extra.ShareTotalAssets, &extra.ShareTotalSupply, &extra.CooldownDuration} {
		if *field == nil {
			*field = new(uint256.Int)
			extra.SourceOK = false
		}
	}

	return &PoolSimulator{
		Pool:    pool.FromEntity(p),
		Extra:   extra,
		Kind:    staticExtra.Kind,
		MinFace: staticExtra.MinFace,
		Gas:     lo.Ternary[int64](staticExtra.Kind == kindAxis, gasAxis, gasCooldown),
	}, nil
}

// quote is QuartzBackstopVault.quoteInstantExit: it fails exactly when executable is false (or
// the view reverts on overflow), and otherwise returns the face and payoutOut. The checks fail in
// the order instantExit reverts in.
func (s *PoolSimulator) quote(shares *uint256.Int) (face, payout uint256.Int, err error) {
	if shares.IsZero() {
		return face, payout, ErrZeroAmount
	}
	t := s.ReferenceAssets
	if t.IsZero() {
		return face, payout, ErrNoLiquidity
	}
	if !s.SourceOK {
		return face, payout, ErrSourceUnavailable
	}
	var ok bool
	if face, ok = shareFace(s.Kind, shares, s.ShareTotalAssets, s.ShareTotalSupply); !ok || face.IsZero() {
		return face, payout, ErrSourceUnavailable
	}
	switch {
	case s.CooldownDuration.IsZero() || s.CooldownDuration.Gt(uMaxTenor):
		return face, payout, ErrTenor
	case face.Lt(s.MinFace):
		return face, payout, ErrFaceTooSmall
	case face.Gt(big256.UMaxU128):
		return face, payout, ErrFaceTooLarge
	}
	within, err := withinCap(s.TotalPendingFace, &face, t)
	if err != nil {
		return face, payout, err
	} else if !within {
		return face, payout, ErrUtilizationCap
	}
	d, err := discount(s.TotalPendingFace, &face, t)
	if err != nil {
		return face, payout, err
	} else if !d.Lt(&face) {
		return face, payout, ErrDiscountTooLarge
	}
	payout.Sub(&face, &d)

	// cap = t * MAX_EPOCH_BUY_BPS / BPS is computed before the limits; epochRoom() is cap - level.
	if _, err = mul(t, uEpochBuyBps); err != nil {
		return face, payout, err
	}
	single, _ := mul(t, uSingleBuyBps) // below t * MAX_EPOCH_BUY_BPS, which fits
	single.Div(&single, uBps)
	switch {
	case payout.Gt(&single):
		return face, payout, ErrSingleBuyCap
	case payout.Gt(s.EpochRoom):
		return face, payout, ErrEpochCap
	case payout.Gt(s.IdleCash):
		return face, payout, ErrInsufficientIdle
	}
	return face, payout, nil
}

func (s *PoolSimulator) CalcAmountOut(params pool.CalcAmountOutParams) (*pool.CalcAmountOutResult, error) {
	if params.TokenAmountIn.Token != s.Info.Tokens[0] || params.TokenOut != s.Info.Tokens[1] {
		return nil, ErrUnsupportedSwap
	}
	shares, err := toUint256(params.TokenAmountIn.Amount)
	if err != nil {
		return nil, err
	}
	face, payout, err := s.quote(shares)
	if err != nil {
		return nil, err
	}
	return &pool.CalcAmountOutResult{
		TokenAmountOut: &pool.TokenAmount{Token: s.Info.Tokens[1], Amount: payout.ToBig()},
		Fee:            &pool.TokenAmount{Token: s.Info.Tokens[1], Amount: bignumber.ZeroBI},
		Gas:            s.Gas,
		SwapInfo:       SwapInfo{Face: &face},
	}, nil
}

// CalcAmountIn returns the fewest shares whose payout covers the amount out. The vault is exact-in
// only, so this searches the exact-in quote; above the most one sale can pay it returns that sale
// and the rest as remaining.
func (s *PoolSimulator) CalcAmountIn(params pool.CalcAmountInParams) (*pool.CalcAmountInResult, error) {
	if params.TokenIn != s.Info.Tokens[0] || params.TokenAmountOut.Token != s.Info.Tokens[1] {
		return nil, ErrUnsupportedSwap
	}
	want, err := toUint256(params.TokenAmountOut.Amount)
	if err != nil {
		return nil, err
	} else if want.IsZero() {
		return nil, ErrZeroAmount
	}
	first, last, err := s.saleRange()
	if err != nil {
		return nil, err
	}

	shares := last
	var remaining *pool.TokenAmount
	if _, maxPayout, _ := s.quote(&last); want.Gt(&maxPayout) {
		var rest uint256.Int
		rest.Sub(want, &maxPayout)
		remaining = &pool.TokenAmount{Token: s.Info.Tokens[1], Amount: rest.ToBig()}
	} else {
		shares = search(first, last, func(x *uint256.Int) bool {
			_, payout, err := s.quote(x)
			return err == nil && !payout.Lt(want)
		})
	}
	face, _, err := s.quote(&shares)
	if err != nil {
		return nil, err
	}
	return &pool.CalcAmountInResult{
		TokenAmountIn:           &pool.TokenAmount{Token: s.Info.Tokens[0], Amount: shares.ToBig()},
		RemainingTokenAmountOut: remaining,
		Fee:                     &pool.TokenAmount{Token: s.Info.Tokens[1], Amount: bignumber.ZeroBI},
		Gas:                     s.Gas,
		SwapInfo:                SwapInfo{Face: &face},
	}, nil
}

// saleRange is the smallest and (up to rounding) the largest executable sale, in shares.
func (s *PoolSimulator) saleRange() (first, last uint256.Int, err error) {
	var ok bool
	if first, ok = sharesForFace(s.Kind, s.MinFace, s.ShareTotalAssets, s.ShareTotalSupply); !ok {
		return first, last, ErrSourceUnavailable
	}
	if _, _, err = s.quote(&first); err != nil {
		return first, last, err
	}
	// Faces above maxFace break the utilization cap or uint128; first is within both, so the
	// subtraction holds and t * 9000 fits.
	maxPending, _ := mul(s.ReferenceAssets, uMaxUtilBps)
	maxPending.Div(&maxPending, uBps)
	var maxFace, beyond uint256.Int
	maxFace.Sub(&maxPending, s.TotalPendingFace)
	beyond.AddUint64(big256.Min(&maxFace, big256.UMaxU128), 1)
	end, ok := sharesForFace(s.Kind, &beyond, s.ShareTotalAssets, s.ShareTotalSupply)
	if !ok {
		end.SetAllOne()
	}
	// The last share amount below end that still quotes: payouts grow with shares, so the caps
	// cut the range once (up to a wei of rounding).
	good, bad := first, end
	var mid uint256.Int
	for {
		if mid.Sub(&bad, &good); !mid.Gt(big256.U1) {
			break
		}
		mid.Rsh(&mid, 1).Add(&mid, &good)
		if _, _, err := s.quote(&mid); err == nil {
			good = mid
		} else {
			bad = mid
		}
	}
	return first, good, nil
}

// search returns the smallest x in [first, last] for which ok holds, given ok(last).
func search(first, last uint256.Int, ok func(*uint256.Int) bool) uint256.Int {
	if ok(&first) {
		return first
	}
	bad, good := first, last
	var mid uint256.Int
	for {
		if mid.Sub(&good, &bad); !mid.Gt(big256.U1) {
			return good
		}
		mid.Rsh(&mid, 1).Add(&mid, &bad)
		if ok(&mid) {
			good = mid
		} else {
			bad = mid
		}
	}
}

// UpdateBalance books a sale the way instantExit does: the vault pays out of idle cash, fills the
// epoch bucket and adds the face to utilization; the source burns the shares and moves the face
// out of its assets. referenceAssets does not move (idle cash becomes pending cost).
func (s *PoolSimulator) UpdateBalance(params pool.UpdateBalanceParams) {
	info, ok := params.SwapInfo.(SwapInfo)
	if !ok || info.Face == nil {
		return
	}
	shares, err := toUint256(params.TokenAmountIn.Amount)
	if err != nil {
		return
	}
	payout, err := toUint256(params.TokenAmountOut.Amount)
	if err != nil {
		return
	}
	s.TotalPendingFace = new(uint256.Int).Add(s.TotalPendingFace, info.Face)
	s.IdleCash = subFloor(s.IdleCash, payout)
	s.EpochRoom = subFloor(s.EpochRoom, payout)
	s.ShareTotalAssets = subFloor(s.ShareTotalAssets, info.Face)
	s.ShareTotalSupply = subFloor(s.ShareTotalSupply, shares)
}

// CloneState copies the struct: UpdateBalance replaces every pointer it changes.
func (s *PoolSimulator) CloneState() pool.IPoolSimulator {
	cloned := *s
	return &cloned
}

func (s *PoolSimulator) CanSwapTo(address string) []string {
	if address == s.Info.Tokens[1] {
		return []string{s.Info.Tokens[0]}
	}
	return []string{}
}

func (s *PoolSimulator) CanSwapFrom(address string) []string {
	if address == s.Info.Tokens[0] {
		return []string{s.Info.Tokens[1]}
	}
	return []string{}
}

// GetMetaInfo: instantExit pulls the shares from the caller, so the vault is the spender.
func (s *PoolSimulator) GetMetaInfo(_, _ string) any {
	return pool.MetaInfo{ApprovalAddress: s.Info.Address, BlockNumber: s.Info.BlockNumber}
}

func toUint256(x *big.Int) (*uint256.Int, error) {
	if x == nil || x.Sign() < 0 {
		return nil, ErrZeroAmount
	}
	u, overflow := uint256.FromBig(x)
	if overflow {
		return nil, ErrOverflow
	}
	return u, nil
}

func subFloor(x, y *uint256.Int) *uint256.Int {
	if x.Lt(y) {
		return new(uint256.Int)
	}
	return new(uint256.Int).Sub(x, y)
}
