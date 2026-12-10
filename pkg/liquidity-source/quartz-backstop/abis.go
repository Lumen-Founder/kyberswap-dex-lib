package quartzbackstop

import (
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/abi"
)

var (
	registryABI = abi.MustParseABI(registryABIData)
	vaultABI    = abi.MustParseABI(vaultABIData)
	shareABI    = abi.MustParseABI(shareABIData)
)
