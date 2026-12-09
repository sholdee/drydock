package ociartifact

import (
	"fmt"
	"net/http"
	"strings"

	"oras.land/oras-go/v2/registry/remote/auth"
	orascreds "oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// ImageRegistryClient builds the HTTP client and per-host credential lookup
// for container image registries (drydock get images / diff images
// --check-images). It deliberately ignores the Username/Password pair: that
// pair goes to every OCI artifact registry of a run, and an image check
// contacts many public hosts (docker.io, quay.io, ghcr.io, ...), so the pair
// would leak one private registry's password to all of them. Only the
// per-host RegistryConfig lookup applies. TLS material follows the OCI Helm
// chart rule: the CA bundle is added to the system pool, so public
// registries keep working beside a private one.
//
// The credential function is nil when RegistryConfig is empty (anonymous).
// The file is validated here, once, so a typo in its path fails the run
// instead of turning every check into an anonymous request.
func (c Credentials) ImageRegistryClient() (*http.Client, auth.CredentialFunc, error) {
	client, configured, err := c.HTTPClient()
	if err != nil {
		return nil, nil, err
	}
	if !configured {
		// A nil base is http.DefaultTransport, wrapped in the ORAS retry
		// policy like helm's registry transport.
		client = &http.Client{Transport: retry.NewTransport(nil)}
	}
	registryConfig := strings.TrimSpace(c.RegistryConfig)
	if registryConfig == "" {
		return client, nil, nil
	}
	if err := validateRegistryConfigFile(registryConfig); err != nil {
		return nil, nil, err
	}
	store, err := orascreds.NewStore(registryConfig, orascreds.StoreOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("--registry-config %q: %w", registryConfig, err)
	}
	return client, orascreds.Credential(store), nil
}

// ImageRegistryPlainHTTP reports whether an image registry host is reached
// over plain HTTP: only a loopback host with no TLS-implying flag, the same
// rule as OCI artifact sources (see clientCreds).
func (c Credentials) ImageRegistryPlainHTTP(host string) bool {
	return isLoopbackURL(host) && !c.hasTLSConfig()
}
