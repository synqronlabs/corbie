package secrets

// DKIMKeyPairSet holds two RSA DKIM key pairs (private PEMs plus their DNS
// TXT records) so selectors rotate without downtime.
type DKIMKeyPairSet struct {
	MXR1PrivateKeyPEM string
	MXR2PrivateKeyPEM string
	MXR1TXT           string
	MXR2TXT           string
}
