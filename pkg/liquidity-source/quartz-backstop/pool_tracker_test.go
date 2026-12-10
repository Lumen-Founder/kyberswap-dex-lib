package quartzbackstop

import (
	"math/big"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/goccy/go-json"
	"github.com/stretchr/testify/require"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/bignumber"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/testutil"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()
	cfg := Config{Registry: mainnetRegistry}
	require.NoError(t, cfg.validate())
	require.Equal(t, "0x00dc5825642dad361416fdfac87a9c54674d5860", cfg.Registry)
	for _, registry := range []string{"", "0x00", "0x0000000000000000000000000000000000000000", "registry"} {
		require.ErrorIs(t, (&Config{Registry: registry}).validate(), ErrInvalidConfig, registry)
	}
}

// Mainnet values at block 26,598,300: the strUSD vault holds nothing; the share token's views and
// previewRedeem(1e24 + 1) as the chain returned them. Methods in revert are left unanswered, so
// their calls fail.
func strUSDResponder(t *testing.T, revert ...string) *testutil.MethodResponder {
	r := testutil.NewMethodResponder(t, vaultABI, shareABI)
	for method, value := range map[string]*big.Int{
		"referenceAssets":  big.NewInt(0),
		"totalPendingFace": big.NewInt(0),
		"idleCash":         big.NewInt(0),
		"epochRoom":        big.NewInt(0),
		"totalAssets":      bignumber.NewBig("54917418201448898135541016"),
		"totalSupply":      bignumber.NewBig("52477055686911180933703849"),
		"cooldownDuration": big.NewInt(604800),
		"previewRedeem":    bignumber.NewBig("1046503419115154207109977"),
	} {
		if !slices.Contains(revert, method) {
			r.Set(method, value)
		}
	}
	return r
}

func trackStrUSD(t *testing.T, responder *testutil.MethodResponder) (entity.Pool, error) {
	t.Helper()
	stub := testutil.NewMulticallStub(t, responder.Respond).At(26598300, 1796887679)
	tracker, err := NewPoolTracker(&Config{DexID: DexType, Registry: mainnetRegistry}, stub.Client())
	require.NoError(t, err)
	p := fixturePool(strUSDVault, strUSD, trUSD, kindCooldown, "{}")
	return tracker.GetNewPoolState(t.Context(), p, pool.GetNewPoolStateParams{})
}

func TestPoolTracker(t *testing.T) {
	t.Parallel()
	tracked, err := trackStrUSD(t, strUSDResponder(t))
	require.NoError(t, err)
	require.JSONEq(t, emptyStrUSD, tracked.Extra)
	require.Equal(t, uint64(26598300), tracked.BlockNumber)
	require.Equal(t, entity.PoolReserves{"0", "0"}, tracked.Reserves)

	// A preview the tracker cannot reproduce (the source changed its conversion) stops quoting.
	tracked, err = trackStrUSD(t, strUSDResponder(t).Set("previewRedeem", bignumber.NewBig("1046503419115154207109978")))
	require.NoError(t, err)
	var extra Extra
	require.NoError(t, json.Unmarshal([]byte(tracked.Extra), &extra))
	require.False(t, extra.SourceOK)

	// So does a source view that reverts, as quoteInstantExit's staticcall would see it.
	for _, method := range []string{"totalAssets", "totalSupply", "cooldownDuration", "previewRedeem"} {
		tracked, err = trackStrUSD(t, strUSDResponder(t, method))
		require.NoError(t, err, method)
		require.NoError(t, json.Unmarshal([]byte(tracked.Extra), &extra))
		require.False(t, extra.SourceOK, method)
	}

	// A vault view that fails is an error, not an empty vault.
	_, err = trackStrUSD(t, strUSDResponder(t, "idleCash"))
	require.ErrorIs(t, err, ErrInvalidState)
}

// The tracker's reserves: the most one sale can pay, and the shares whose face is that much.
func TestReserves(t *testing.T) {
	t.Parallel()
	sim := fixtureSim(t, strUSDVault, strUSD, trUSD, kindCooldown, seasonedStrUSD)
	require.Equal(t, entity.PoolReserves{"191093918231648039387547", "200000000000000000000000"},
		reserves(StaticExtra{Kind: kindCooldown, MinFace: sim.MinFace}, sim.Extra))
}

func TestPoolsListUpdater(t *testing.T) {
	t.Parallel()
	registry := common.HexToAddress(mainnetRegistry)
	vaults := []common.Address{common.HexToAddress(strUSDVault), common.HexToAddress(sUSDxVault)}
	tokens := map[common.Address][2]common.Address{
		vaults[0]: {common.HexToAddress(strUSD), common.HexToAddress(trUSD)},
		vaults[1]: {common.HexToAddress(sUSDx), common.HexToAddress(usdx)},
	}
	respond := func(target common.Address, data []byte) (bool, []byte) {
		if target == registry {
			method, err := registryABI.MethodById(data[:4])
			require.NoError(t, err)
			args, err := method.Inputs.Unpack(data[4:])
			require.NoError(t, err)
			which := args[0].(uint8)
			if int(which) >= len(vaults) {
				return false, nil // UnknownQueue()
			}
			out, err := method.Outputs.Pack(vaults[which])
			require.NoError(t, err)
			return true, out
		}
		method, err := vaultABI.MethodById(data[:4])
		require.NoError(t, err)
		var out []byte
		switch method.Name {
		case "SHARE":
			out, err = method.Outputs.Pack(tokens[target][0])
		case "asset":
			out, err = method.Outputs.Pack(tokens[target][1])
		case "KIND":
			out, err = method.Outputs.Pack(map[common.Address]uint8{vaults[0]: kindCooldown, vaults[1]: kindAxis}[target])
		case "MIN_FACE":
			out, err = method.Outputs.Pack(bignumber.NewBig("100000000000000000000"))
		}
		require.NoError(t, err)
		return true, out
	}
	stub := testutil.NewMulticallStub(t, respond)
	lister, err := NewPoolsListUpdater(&Config{DexID: DexType, Registry: mainnetRegistry}, stub.Client())
	require.NoError(t, err)

	pools, metadata, err := lister.GetNewPools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, pools, 2)
	require.Equal(t, strUSDVault, pools[0].Address)
	require.Equal(t, []string{strUSD, trUSD}, []string{pools[0].Tokens[0].Address, pools[0].Tokens[1].Address})
	require.Equal(t, []string{sUSDx, usdx}, []string{pools[1].Tokens[0].Address, pools[1].Tokens[1].Address})
	require.JSONEq(t, `{"kind":0,`+minFace100+`}`, pools[0].StaticExtra)
	require.JSONEq(t, `{"kind":1,`+minFace100+`}`, pools[1].StaticExtra)

	// The registry is immutable: a second run lists nothing new.
	pools, _, err = lister.GetNewPools(t.Context(), metadata)
	require.NoError(t, err)
	require.Empty(t, pools)
}
