package model

// SigningKey signs access tokens: this instance's RS256 keys and the public
// halves imported from federated peers. Release bundle keys are
// BundleSigningKey. The private key and passphrase are sealed and never
// serialised.
type SigningKey struct {
	Alias      string
	PublicKey  string
	PrivateKey string `json:"-"`
	Passphrase string `json:"-"`
}
