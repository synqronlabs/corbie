package secrets

// DKIMKeyPairSet holds two RSA DKIM key pairs (private PEMs plus their DNS
// TXT records) so selectors rotate without downtime.
//
// MXR1PrivateKeyPEM and MXR2PrivateKeyPEM hold the active (mxr1) and staging
// (mxr2) selectors' RSA private keys in PEM form. MXR1TXT and MXR2TXT hold the
// DNS TXT records publishing their public keys.
type DKIMKeyPairSet struct {
	MXR1PrivateKeyPEM string
	MXR2PrivateKeyPEM string
	MXR1TXT           string
	MXR2TXT           string
}
