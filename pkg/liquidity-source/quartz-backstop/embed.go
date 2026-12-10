package quartzbackstop

import _ "embed"

//go:embed abis/Registry.json
var registryABIData []byte

//go:embed abis/Vault.json
var vaultABIData []byte

//go:embed abis/Share.json
var shareABIData []byte
