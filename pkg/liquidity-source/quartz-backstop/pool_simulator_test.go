package quartzbackstop

import (
	"fmt"
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/bignumber"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/testutil"
)

const (
	strUSDVault = "0x6a5729901430a34578f546964fce69642574b03d"
	strUSD      = "0x280839980a7ed0d7717f64125fe241012e5f5815"
	trUSD       = "0xd0580192e98ea6ceb9c7b6191ed2e27560911697"
	sUSDxVault  = "0x526873204d37cf40aca227f9b4d57293a967a0ef"
	sUSDx       = "0xeb892628d1e58bc475a6dcb7f5dbc4f591632aa4"
	usdx        = "0xa1fa7777974312f7d801a8880714a218f76233f8"

	minFace100 = `"minFace":"100000000000000000000"`

	// The strUSD vault on mainnet at block 26,598,300: no deposits.
	emptyStrUSD = `{"referenceAssets":"0","totalPendingFace":"0","idleCash":"0","epochRoom":"0",` +
		`"shareTotalAssets":"54917418201448898135541016","shareTotalSupply":"52477055686911180933703849",` +
		`"cooldownDuration":"604800","sourceOK":true}`
	// The strUSD and sUSDx vaults on a mainnet fork after an LP deposited 1,000,000 of the payout
	// asset and the deposit seasoned for 25 h (fork blocks 26,598,310 and 26,598,319), as the
	// tracker read them.
	seasonedStrUSD = `{"referenceAssets":"1000000000000000000000000","totalPendingFace":"0",` +
		`"idleCash":"1000000000000000000000000","epochRoom":"500000000000000000000000",` +
		`"shareTotalAssets":"54922789979425088611731491","shareTotalSupply":"52477055686911180933703849",` +
		`"cooldownDuration":"604800","sourceOK":true}`
	seasonedSUSDx = `{"referenceAssets":"1000000000000000000000000","totalPendingFace":"0",` +
		`"idleCash":"1000000000000000000000000","epochRoom":"500000000000000000000000",` +
		`"shareTotalAssets":"35944357340837325537710694","shareTotalSupply":"33895058302333563899951506",` +
		`"cooldownDuration":"604800","sourceOK":true}`
)

func fixturePool(vault, share, asset string, kind uint8, extra string) entity.Pool {
	return entity.Pool{
		Address:     vault,
		Exchange:    DexType,
		Type:        DexType,
		BlockNumber: 26598310,
		Reserves:    entity.PoolReserves{"0", "0"},
		Tokens: []*entity.PoolToken{
			{Address: share, Decimals: 18, Swappable: true},
			{Address: asset, Decimals: 18, Swappable: true},
		},
		Extra:       extra,
		StaticExtra: fmt.Sprintf(`{"kind":%d,%s}`, kind, minFace100),
	}
}

func fixtureSim(t *testing.T, vault, share, asset string, kind uint8, extra string) *PoolSimulator {
	t.Helper()
	sim, err := NewPoolSimulator(pool.FactoryParams{EntityPool: fixturePool(vault, share, asset, kind, extra)})
	require.NoError(t, err)
	return sim
}

// While the vault holds no seasoned deposit (all three on mainnet at publication), nothing quotes
// and nothing panics.
func TestPoolSimulator_EmptyVault(t *testing.T) {
	t.Parallel()
	sim := fixtureSim(t, strUSDVault, strUSD, trUSD, kindCooldown, emptyStrUSD)
	huge := new(big.Int).Lsh(big.NewInt(1), 300)
	for _, amount := range []*big.Int{big.NewInt(0), big.NewInt(1), bignumber.NewBig("1000000000000000000000"),
		bignumber.NewBig("1000000000000000000000000000"), huge, big.NewInt(-1), nil} {
		result, err := sim.CalcAmountOut(pool.CalcAmountOutParams{
			TokenAmountIn: pool.TokenAmount{Token: strUSD, Amount: amount},
			TokenOut:      trUSD,
		})
		require.Error(t, err, "amount %v", amount)
		require.Nil(t, result)
	}
	_, err := sim.CalcAmountIn(pool.CalcAmountInParams{
		TokenAmountOut: pool.TokenAmount{Token: trUSD, Amount: bignumber.NewBig("1000000000000000000000")},
		TokenIn:        strUSD,
	})
	require.ErrorIs(t, err, ErrNoLiquidity)

	// A pool listed and never tracked quotes nothing either.
	untracked := fixtureSim(t, strUSDVault, strUSD, trUSD, kindCooldown, "{}")
	_, err = untracked.CalcAmountOut(pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: strUSD, Amount: bignumber.NewBig("1000000000000000000000")},
		TokenOut:      trUSD,
	})
	require.ErrorIs(t, err, ErrNoLiquidity)
}

// Sales on the fork, in order, each booked before the next: amounts out are what
// quoteInstantExit returned and what instantExit paid on the fork, and an empty value is a sale
// the vault refused (below MIN_FACE, single-buy cap, epoch cap).
func TestPoolSimulator_ForkSequence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		sim   *PoolSimulator
		sales [][2]string
	}{
		{"strUSD", fixtureSim(t, strUSDVault, strUSD, trUSD, kindCooldown, seasonedStrUSD), [][2]string{
			{"47773479557912009847", ""},
			{"955469591158240196938", "996495666666666666666"},
			{"57328175469494411816265", "59773879999999999999999"},
			{"238867397789560049234434", ""},
			{"171984526408483235448793", "179134439999999999999999"},
			{"171984526408483235448793", "178853639999999999999999"},
			{"95546959115824019693774", ""},
			{"66882871381076813785642", "69478359999999999999999"},
		}},
		{"sUSDx", fixtureSim(t, sUSDxVault, sUSDx, usdx, kindAxis, seasonedSUSDx), [][2]string{
			{"47149345279605960097", ""},
			{"942986905592119201934", "996495666666666666666"},
			{"56579214335527152116009", "59773880000000000000000"},
			{"235746726398029800483369", ""},
			{"169737643006581456348026", "179134440000000000000000"},
			{"169737643006581456348026", "178853640000000000000000"},
			{"94298690559211920193348", ""},
			{"66009083391448344135344", "69478360000000000000000"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.TestCalcAmountOutWithUpdateBalance(t, tc.sim, map[int]map[int][][][2]string{0: {1: {tc.sales}}})
		})
	}
}

func TestPoolSimulator_Errors(t *testing.T) {
	t.Parallel()
	sim := fixtureSim(t, strUSDVault, strUSD, trUSD, kindCooldown, seasonedStrUSD)
	for _, tc := range []struct {
		shares string
		err    error
	}{
		{"47773479557912009847", ErrFaceTooSmall},
		{"238867397789560049234434", ErrSingleBuyCap},
		{"1000000000000000000000000", ErrUtilizationCap},
	} {
		_, err := sim.CalcAmountOut(pool.CalcAmountOutParams{
			TokenAmountIn: pool.TokenAmount{Token: strUSD, Amount: bignumber.NewBig(tc.shares)},
			TokenOut:      trUSD,
		})
		require.ErrorIs(t, err, tc.err, tc.shares)
	}

	// Only share token -> payout asset.
	_, err := sim.CalcAmountOut(pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: trUSD, Amount: bignumber.NewBig("1000000000000000000000")},
		TokenOut:      strUSD,
	})
	require.ErrorIs(t, err, ErrUnsupportedSwap)
	require.Equal(t, []string{trUSD}, sim.CanSwapFrom(strUSD))
	require.Empty(t, sim.CanSwapFrom(trUSD))
	require.Equal(t, []string{strUSD}, sim.CanSwapTo(trUSD))
	require.Empty(t, sim.CanSwapTo(strUSD))
	require.Equal(t, pool.MetaInfo{ApprovalAddress: strUSDVault, BlockNumber: 26598310}, sim.GetMetaInfo(strUSD, trUSD))

	// A source whose preview could not be reproduced quotes nothing.
	sim.SourceOK = false
	_, err = sim.CalcAmountOut(pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: strUSD, Amount: bignumber.NewBig("955469591158240196938")},
		TokenOut:      trUSD,
	})
	require.ErrorIs(t, err, ErrSourceUnavailable)
}

func TestPoolSimulator_CalcAmountIn(t *testing.T) {
	t.Parallel()
	testutil.TestCalcAmountIn(t, fixtureSim(t, strUSDVault, strUSD, trUSD, kindCooldown, seasonedStrUSD))
	testutil.TestCalcAmountIn(t, fixtureSim(t, sUSDxVault, sUSDx, usdx, kindAxis, seasonedSUSDx))
}

func TestPoolSimulator_CloneState(t *testing.T) {
	t.Parallel()
	sim := fixtureSim(t, strUSDVault, strUSD, trUSD, kindCooldown, seasonedStrUSD)
	testutil.TestCloneState(t, sim, pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: strUSD, Amount: bignumber.NewBig("57328175469494411816265")},
		TokenOut:      trUSD,
	}, nil)
}
