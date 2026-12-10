package quartzbackstop

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/KyberNetwork/ethrpc"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/testutil"
)

// Ethereum mainnet QuartzBackstopRegistry (github.com/plinth-protocol/quartz-v1, v1.1.0).
const mainnetRegistry = "0x00DC5825642DAd361416FDfAc87a9c54674D5860"

var forkABI = func() abi.ABI {
	parsed, err := abi.JSON(strings.NewReader(`[
	{"type":"function","name":"balanceOf","stateMutability":"view","inputs":[{"type":"address"}],"outputs":[{"type":"uint256"}]},
	{"type":"function","name":"decimals","stateMutability":"view","inputs":[],"outputs":[{"type":"uint8"}]},
	{"type":"function","name":"approve","stateMutability":"nonpayable","inputs":[{"type":"address"},{"type":"uint256"}],"outputs":[{"type":"bool"}]},
	{"type":"function","name":"deposit","stateMutability":"nonpayable","inputs":[{"type":"uint256"},{"type":"address"}],"outputs":[{"type":"uint256"}]}
	]`))
	if err != nil {
		panic(err)
	}
	return parsed
}()

// Errors QuartzBackstopVault.instantExit reverts with, by selector.
var vaultErrors = map[string]error{
	"NoLiquidity()":      ErrNoLiquidity,
	"FaceTooSmall()":     ErrFaceTooSmall,
	"FaceTooLarge()":     ErrFaceTooLarge,
	"TenorTooLong()":     ErrTenor,
	"UtilizationCap()":   ErrUtilizationCap,
	"SingleBuyCap()":     ErrSingleBuyCap,
	"EpochCap()":         ErrEpochCap,
	"InsufficientIdle()": ErrInsufficientIdle,
}

// TestForkExactness runs the lister, the tracker and the simulator against the deployed vaults on
// a local fork of Ethereum mainnet, and checks every sale three ways: the simulator's amount out,
// quoteInstantExit, and what a real instantExit pays, to the wei. Sales that the simulator refuses
// must be refused by quoteInstantExit and revert with the matching error. Run it against a fork
// that nothing else uses (it deposits, sells and moves time):
//
//	anvil --fork-url <mainnet rpc>
//	QUARTZ_BACKSTOP_FORK_RPC=http://127.0.0.1:8545 go test -run TestForkExactness -v ./pkg/liquidity-source/quartz-backstop/
func TestForkExactness(t *testing.T) {
	f := newFork(t, testutil.LiveURL(t, "QUARTZ_BACKSTOP_FORK_RPC"))
	cfg := &Config{DexID: DexType, Registry: mainnetRegistry}
	lister, err := NewPoolsListUpdater(cfg, f.ethrpc)
	require.NoError(t, err)
	pools, _, err := lister.GetNewPools(f.ctx, nil)
	require.NoError(t, err)
	require.Len(t, pools, 3)
	tracker, err := NewPoolTracker(cfg, f.ethrpc)
	require.NoError(t, err)

	// While a vault holds no seasoned deposit, nothing quotes.
	for _, p := range pools {
		sim := f.track(t, tracker, p)
		decimals := f.decimals(t, p.Tokens[0].Address)
		for _, tokens := range []int64{100, 1_000, 1_000_000} {
			shares := new(big.Int).Mul(big.NewInt(tokens), pow10(decimals))
			_, err := sim.CalcAmountOut(pool.CalcAmountOutParams{
				TokenAmountIn: pool.TokenAmount{Token: p.Tokens[0].Address, Amount: shares},
				TokenOut:      p.Tokens[1].Address,
			})
			require.ErrorIs(t, err, ErrNoLiquidity)
			q := f.quote(t, p.Address, shares)
			require.False(t, q.executable, "%s quoted %s with no deposits", p.Address, q.payout)
		}
	}

	// An LP deposits a million tokens into each vault; the deposits season over 24 h.
	lp, seller, recipient := common.HexToAddress("0x1100000000000000000000000000000000000011"),
		common.HexToAddress("0x2200000000000000000000000000000000000022"),
		common.HexToAddress("0x3300000000000000000000000000000000000033")
	for _, p := range pools {
		asset, vault := common.HexToAddress(p.Tokens[1].Address), common.HexToAddress(p.Address)
		amount := new(big.Int).Mul(big.NewInt(1_000_000), pow10(f.decimals(t, p.Tokens[1].Address)))
		f.deal(t, asset, lp, amount)
		f.send(t, lp, asset, forkABI, "approve", vault, amount)
		f.send(t, lp, vault, forkABI, "deposit", amount, lp)
		share := common.HexToAddress(p.Tokens[0].Address)
		f.deal(t, share, seller, new(big.Int).Mul(big.NewInt(10_000_000), pow10(f.decimals(t, p.Tokens[0].Address))))
		f.send(t, seller, share, forkABI, "approve", vault, abi.MaxUint256)
	}
	f.advance(t, 25*3600)

	// Sale sizes by face as bps of the reference assets, in two epochs: the first fills the epoch
	// bucket and hits the single-buy cap; the second crosses the 75 % kink and hits the 90 % cap.
	// A zero size means 50 tokens, below MIN_FACE.
	epochs := [][]uint64{
		{0, 10, 600, 2_500, 1_800, 1_800, 1_000, 700},
		{1_500, 1_200, 1_400, 1_350, 50},
	}
	for _, p := range pools {
		t.Run(p.Address, func(t *testing.T) {
			for e, sizes := range epochs {
				if e > 0 {
					f.advance(t, 25*3600)
				}
				f.freeze(t)
				sim := f.track(t, tracker, p) // carried across the epoch's sales with UpdateBalance
				for _, bps := range sizes {
					shares := f.sharesFor(t, sim, bps)
					f.sell(t, tracker, p, sim, seller, recipient, shares)
				}
			}
		})
	}
}

type fork struct {
	ctx    context.Context
	rpc    *rpc.Client
	ethrpc *ethrpc.Client
	frozen uint64 // block timestamp every transaction is mined at, 0 for the node's own clock
}

func newFork(t *testing.T, url string) *fork {
	client, err := rpc.DialContext(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	f := &fork{
		ctx:    t.Context(),
		rpc:    client,
		ethrpc: ethrpc.New(url).SetMulticallContract(testutil.Multicall3),
	}
	// Leave the fork as it was, so the test can run again on the same node.
	var snapshot hexutil.Big
	f.do(t, &snapshot, "evm_snapshot")
	t.Cleanup(func() {
		var reverted bool
		_ = client.CallContext(context.Background(), &reverted, "evm_revert", &snapshot)
	})
	return f
}

func pow10(decimals uint8) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
}

func (f *fork) do(t *testing.T, result any, method string, args ...any) {
	t.Helper()
	require.NoError(t, f.rpc.CallContext(f.ctx, result, method, args...), method)
}

func (f *fork) call(to common.Address, data []byte, from common.Address) ([]byte, error) {
	var out hexutil.Bytes
	err := f.rpc.CallContext(f.ctx, &out, "eth_call", map[string]any{
		"from": from, "to": to, "data": hexutil.Bytes(data),
	}, "latest")
	return out, err
}

func (f *fork) view(t *testing.T, contract abi.ABI, to common.Address, method string, args ...any) []any {
	t.Helper()
	data, err := contract.Pack(method, args...)
	require.NoError(t, err)
	out, err := f.call(to, data, common.Address{})
	require.NoError(t, err, method)
	values, err := contract.Unpack(method, out)
	require.NoError(t, err, method)
	return values
}

func (f *fork) decimals(t *testing.T, token string) uint8 {
	t.Helper()
	return f.view(t, forkABI, common.HexToAddress(token), "decimals")[0].(uint8)
}

func (f *fork) balance(t *testing.T, token, holder common.Address) *big.Int {
	t.Helper()
	return f.view(t, forkABI, token, "balanceOf", holder)[0].(*big.Int)
}

// send mines one transaction from an impersonated account and returns its receipt.
func (f *fork) send(t *testing.T, from, to common.Address, contract abi.ABI, method string, args ...any) map[string]any {
	t.Helper()
	data, err := contract.Pack(method, args...)
	require.NoError(t, err)
	f.do(t, nil, "anvil_impersonateAccount", from)
	f.do(t, nil, "anvil_setBalance", from, hexutil.EncodeBig(big.NewInt(1e18)))
	if f.frozen != 0 {
		f.do(t, nil, "evm_setNextBlockTimestamp", hexutil.EncodeUint64(f.frozen))
	}
	var hash common.Hash
	f.do(t, &hash, "eth_sendTransaction", map[string]any{
		"from": from, "to": to, "data": hexutil.Bytes(data), "gas": hexutil.EncodeUint64(5_000_000),
	})
	var receipt map[string]any
	for range 100 {
		if f.do(t, &receipt, "eth_getTransactionReceipt", hash); receipt != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	require.NotNil(t, receipt, "no receipt for %s", hash)
	require.Equal(t, "0x1", receipt["status"], "%s %s reverted", to, method)
	return receipt
}

// deal sets holder's balance of an ERC-20, as forge's deal does: it tries each storage slot that
// balanceOf reads (from a debug_traceCall) until balanceOf returns the amount.
func (f *fork) deal(t *testing.T, token, holder common.Address, amount *big.Int) {
	t.Helper()
	data, err := forkABI.Pack("balanceOf", holder)
	require.NoError(t, err)
	var trace struct {
		StructLogs []struct {
			Op    string   `json:"op"`
			Stack []string `json:"stack"`
		} `json:"structLogs"`
	}
	f.do(t, &trace, "debug_traceCall", map[string]any{"to": token, "data": hexutil.Bytes(data)}, "latest",
		map[string]any{})
	value := common.BigToHash(amount)
	for _, log := range trace.StructLogs {
		if log.Op != "SLOAD" || len(log.Stack) == 0 {
			continue
		}
		key := common.HexToHash(log.Stack[len(log.Stack)-1])
		var original common.Hash
		f.do(t, &original, "eth_getStorageAt", token, key, "latest")
		f.do(t, nil, "anvil_setStorageAt", token, key, value)
		// A slot that is not the balance (a proxy's implementation slot, say) may break the call.
		if out, err := f.call(token, data, common.Address{}); err == nil && len(out) == 32 &&
			new(big.Int).SetBytes(out).Cmp(amount) == 0 {
			return
		}
		f.do(t, nil, "anvil_setStorageAt", token, key, original)
	}
	t.Fatalf("no balance slot found for %s", token)
}

// advance moves the clock forward and mines a block.
func (f *fork) advance(t *testing.T, seconds uint64) {
	t.Helper()
	f.frozen = 0
	f.do(t, nil, "evm_increaseTime", hexutil.EncodeUint64(seconds))
	f.do(t, nil, "evm_mine")
}

// freeze mines every later transaction at the latest block's timestamp, so that views that
// depend on block.timestamp (reference assets, the epoch bucket, vesting) do not move between a
// snapshot and the sales that follow it.
func (f *fork) freeze(t *testing.T) {
	t.Helper()
	var block struct {
		Timestamp hexutil.Uint64 `json:"timestamp"`
	}
	f.do(t, &block, "eth_getBlockByNumber", "latest", false)
	f.frozen = uint64(block.Timestamp)
}

func (f *fork) track(t *testing.T, tracker *PoolTracker, p entity.Pool) *PoolSimulator {
	t.Helper()
	tracked, err := tracker.GetNewPoolState(f.ctx, p, pool.GetNewPoolStateParams{})
	require.NoError(t, err)
	sim, err := NewPoolSimulator(pool.FactoryParams{EntityPool: tracked})
	require.NoError(t, err)
	require.True(t, sim.SourceOK, "%s: source preview check failed", p.Address)
	t.Logf("tracked %s at block %d: %s reserves %v", p.Address, tracked.BlockNumber, tracked.Extra, tracked.Reserves)
	return sim
}

type onChainQuote struct {
	payout, face, discountBps *big.Int
	executable                bool
}

func (f *fork) quote(t *testing.T, vault string, shares *big.Int) onChainQuote {
	t.Helper()
	out := f.view(t, vaultABI, common.HexToAddress(vault), "quoteInstantExit", shares)
	return onChainQuote{out[0].(*big.Int), out[1].(*big.Int), out[2].(*big.Int), out[3].(bool)}
}

// sharesFor is the share amount whose face is bps of the reference assets (50 tokens for 0).
func (f *fork) sharesFor(t *testing.T, sim *PoolSimulator, bps uint64) *big.Int {
	t.Helper()
	face := new(uint256.Int).Mul(sim.MinFace, uint256.NewInt(50))
	face.Div(face, uint256.NewInt(100))
	if bps != 0 {
		face.Mul(sim.ReferenceAssets, uint256.NewInt(bps))
		face.Div(face, uBps)
	}
	shares, ok := sharesForFace(sim.Kind, face, sim.ShareTotalAssets, sim.ShareTotalSupply)
	require.True(t, ok)
	return shares.ToBig()
}

// sell compares the simulator, quoteInstantExit and a real instantExit for one sale, then books it
// in the simulator and checks the booked state against a fresh track.
func (f *fork) sell(t *testing.T, tracker *PoolTracker, p entity.Pool, sim *PoolSimulator,
	seller, recipient common.Address, shares *big.Int) {
	t.Helper()
	vault, share, asset := common.HexToAddress(p.Address), common.HexToAddress(p.Tokens[0].Address),
		common.HexToAddress(p.Tokens[1].Address)
	params := pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: p.Tokens[0].Address, Amount: shares},
		TokenOut:      p.Tokens[1].Address,
	}
	result, simErr := sim.CalcAmountOut(params)
	q := f.quote(t, p.Address, shares)

	data, err := vaultABI.Pack("instantExit", shares, big.NewInt(0), recipient)
	require.NoError(t, err)
	_, callErr := f.call(vault, data, seller)

	if simErr != nil {
		require.False(t, q.executable, "simulator refused %s shares (%v), quote executable", shares, simErr)
		require.Error(t, callErr, "simulator refused %s shares (%v), instantExit succeeds", shares, simErr)
		require.ErrorIs(t, simErr, revertReason(t, callErr), "shares %s", shares)
		t.Logf("SALE %s kind=%d shares=%s refused: %v (quote face %s, executable false, instantExit reverts)",
			p.Address, sim.Kind, shares, simErr, q.face)
		return
	}
	require.NoError(t, callErr, "simulator quoted %s shares, instantExit reverts", shares)
	require.True(t, q.executable, "simulator quoted %s shares, quote not executable", shares)
	got := result.TokenAmountOut.Amount
	require.Equal(t, q.payout.String(), got.String(), "amount out vs quoteInstantExit, %s shares", shares)
	require.Equal(t, q.face.String(), result.SwapInfo.(SwapInfo).Face.Dec(), "face, %s shares", shares)

	before := f.balance(t, asset, recipient)
	shareBefore := f.balance(t, share, seller)
	receipt := f.send(t, seller, vault, vaultABI, "instantExit", shares, got, recipient)
	received := new(big.Int).Sub(f.balance(t, asset, recipient), before)
	require.Equal(t, got.String(), received.String(), "amount out vs received, %s shares", shares)
	require.Equal(t, shares.String(), new(big.Int).Sub(shareBefore, f.balance(t, share, seller)).String())
	gasUsed, err := hexutil.DecodeUint64(receipt["gasUsed"].(string))
	require.NoError(t, err)

	t.Logf("SALE %s kind=%d shares=%s face=%s simulator=%s quote=%s received=%s diff=0 gasUsed=%d",
		p.Address, sim.Kind, shares, q.face, got, q.payout, received, gasUsed)

	sim.UpdateBalance(pool.UpdateBalanceParams{
		TokenAmountIn:  params.TokenAmountIn,
		TokenAmountOut: *result.TokenAmountOut,
		Fee:            *result.Fee,
		SwapInfo:       result.SwapInfo,
	})
	fresh := f.track(t, tracker, p)
	require.Equal(t, fresh.Extra, sim.Extra, "state booked by UpdateBalance vs a fresh track")
}

// revertReason maps the custom error a call reverted with to this package's error.
func revertReason(t *testing.T, err error) error {
	t.Helper()
	var dataErr rpc.DataError
	require.True(t, errors.As(err, &dataErr), "no revert data: %v", err)
	data, ok := dataErr.ErrorData().(string)
	require.True(t, ok, "revert data %v", dataErr.ErrorData())
	for signature, mapped := range vaultErrors {
		if strings.HasPrefix(data, hexutil.Encode(crypto.Keccak256([]byte(signature))[:4])) {
			return mapped
		}
	}
	return fmt.Errorf("unmapped revert %s", data)
}
