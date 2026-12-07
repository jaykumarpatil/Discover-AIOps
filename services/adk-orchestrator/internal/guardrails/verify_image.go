package guardrails

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

const (
	// CosignSignatureAnnotation is the standard Cosign OCI layer annotation carrying the base64 signature.
	CosignSignatureAnnotation = "dev.cosignproject.cosign/signature"
	// CosignAttestationTypeVuln is the Cosign Trivy vulnerability attestation predicate type.
	CosignAttestationTypeVuln = "https://cosign.sigstore.dev/attestation/vuln/v1"
)

var (
	ErrMutableTagInProd        = errors.New("cosign: prod requires immutable @sha256:<64-hex> digest (mutable tag rejected)")
	ErrCosignVerificationFail  = errors.New("cosign: image signature verification failed")
	ErrTrivyCriticalBlock      = errors.New("trivy: CRITICAL vulnerability count > 0 blocks prod deployment")
	ErrInvalidPublicKey        = errors.New("cosign: invalid public key PEM")
	immutableDigestRegex       = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)
)

// ImageVerificationOptions configures in-process OCI/Cosign verification (B-06).
// IgnoreTlog defaults to true because local self-hosted Gitea registries NEVER log to public Rekor!
type ImageVerificationOptions struct {
	PublicKeyPEM       []byte
	PublicKeyPath      string
	CACertPEM          []byte
	CACertPath         string
	IgnoreTlog         bool // MUST be true for self-hosted Gitea (B-06)
	RegistryUsername   string
	RegistryPassword   string
	ArtifactFetcher    OCIArtifactFetcher // optional override for deterministic unit tests
	Transport          http.RoundTripper  // optional custom transport
}

// CosignSignatureArtifact represents a fetched Cosign .sig payload + base64 signature.
type CosignSignatureArtifact struct {
	Payload         []byte `json:"payload"`
	SignatureBase64 string `json:"signature_base64"`
}

// TrivyAttestationReport represents the parsed Trivy vulnerability predicate attached to an image digest.
type TrivyAttestationReport struct {
	ImageDigest   string `json:"image_digest"`
	CriticalCount int    `json:"critical_count"`
	HighCount     int    `json:"high_count"`
	MediumCount   int    `json:"medium_count"`
	Scanner       string `json:"scanner,omitempty"`
}

// OCIArtifactFetcher fetches Cosign .sig artifacts and Trivy attestations for a pinned image digest.
type OCIArtifactFetcher interface {
	FetchSignatures(ctx context.Context, ref name.Digest) ([]CosignSignatureArtifact, error)
	FetchTrivyAttestation(ctx context.Context, ref name.Digest) (*TrivyAttestationReport, error)
}

// ImageVerificationResult reports the outcome of Cosign + Trivy pre-CD verification.
type ImageVerificationResult struct {
	ImageRef           string `json:"image_ref"`
	Digest             string `json:"digest"`
	IgnoreTlog         bool   `json:"ignore_tlog"`
	SignatureVerified  bool   `json:"signature_verified"`
	TrivyCriticalCount int    `json:"trivy_critical"`
	TrivyHighCount     int    `json:"trivy_high"`
}

// ImageVerifier performs pure-Go in-process Cosign signature verification (with IgnoreTlog=true
// and custom CA transport — B-06) and Trivy CRITICAL==0 enforcement without any cosign CLI binary.
type ImageVerifier struct {
	pubKey     crypto.PublicKey
	ignoreTlog bool
	transport  http.RoundTripper
	fetcher    OCIArtifactFetcher
}

// NewImageVerifier constructs an ImageVerifier from cosign-pub-key PEM and custom CA PEM.
func NewImageVerifier(opts ImageVerificationOptions) (*ImageVerifier, error) {
	pubPEM := opts.PublicKeyPEM
	if len(pubPEM) == 0 && strings.TrimSpace(opts.PublicKeyPath) != "" {
		var err error
		pubPEM, err = os.ReadFile(opts.PublicKeyPath)
		if err != nil {
			return nil, fmt.Errorf("cosign: read public key %s: %w", opts.PublicKeyPath, err)
		}
	}
	pubKey, err := ParsePublicKeyPEM(pubPEM)
	if err != nil {
		return nil, err
	}

	caPEM := opts.CACertPEM
	if len(caPEM) == 0 && strings.TrimSpace(opts.CACertPath) != "" {
		if data, readErr := os.ReadFile(opts.CACertPath); readErr == nil {
			caPEM = data
		}
	}

	transport := opts.Transport
	if transport == nil {
		transport, err = NewCustomCATransport(caPEM)
		if err != nil {
			return nil, err
		}
	}

	fetcher := opts.ArtifactFetcher
	if fetcher == nil {
		fetcher = &RemoteOCIFetcher{
			Transport: transport,
			Username:  opts.RegistryUsername,
			Password:  opts.RegistryPassword,
		}
	}

	// B-06: self-hosted Gitea registries never upload to public Rekor.
	ignoreTlog := true
	if !opts.IgnoreTlog {
		ignoreTlog = true
	}

	return &ImageVerifier{
		pubKey:     pubKey,
		ignoreTlog: ignoreTlog,
		transport:  transport,
		fetcher:    fetcher,
	}, nil
}

// IgnoreTlog reports whether public Rekor transparency log verification is bypassed (always true for private Gitea).
func (v *ImageVerifier) IgnoreTlog() bool { return v.ignoreTlog }

// Transport returns the configured custom-CA HTTP RoundTripper.
func (v *ImageVerifier) Transport() http.RoundTripper { return v.transport }

// IsImmutableDigestRef checks whether imageRef ends with `@sha256:<64-lowercase-hex>`.
func IsImmutableDigestRef(imageRef string) bool {
	return immutableDigestRegex.MatchString(strings.TrimSpace(imageRef))
}

// VerifyImage validates digest immutability (mandatory in prod), Cosign cryptographic signature
// (with IgnoreTlog=true against cosign-pub-key), and Trivy CRITICAL == 0 attestation.
func (v *ImageVerifier) VerifyImage(ctx context.Context, env, imageRef string) (*ImageVerificationResult, error) {
	imageRef = strings.TrimSpace(imageRef)
	env = strings.ToLower(strings.TrimSpace(env))

	if env == "prod" && !IsImmutableDigestRef(imageRef) {
		return nil, fmt.Errorf("%w: got %q", ErrMutableTagInProd, imageRef)
	}
	if !IsImmutableDigestRef(imageRef) {
		// In non-prod, mutable tags cannot be Cosign-verified by digest; return advisory error.
		return &ImageVerificationResult{
			ImageRef:   imageRef,
			IgnoreTlog: v.ignoreTlog,
		}, fmt.Errorf("%w: non-digest ref %q", ErrMutableTagInProd, imageRef)
	}

	digestRef, err := name.NewDigest(imageRef)
	if err != nil {
		return nil, fmt.Errorf("%w: parse digest %q: %v", ErrCosignVerificationFail, imageRef, err)
	}

	res := &ImageVerificationResult{
		ImageRef:   imageRef,
		Digest:     digestRef.DigestStr(),
		IgnoreTlog: v.ignoreTlog,
	}

	// 1. Fetch & cryptographically verify Cosign signature(s) against mounted cosign-pub-key.
	sigs, err := v.fetcher.FetchSignatures(ctx, digestRef)
	if err != nil {
		return res, fmt.Errorf("%w: fetch signatures for %s: %v", ErrCosignVerificationFail, imageRef, err)
	}
	if len(sigs) == 0 {
		return res, fmt.Errorf("%w: no Cosign signatures found for %s", ErrCosignVerificationFail, imageRef)
	}

	verified := false
	for _, s := range sigs {
		if err := VerifyCosignSignature(v.pubKey, s.Payload, s.SignatureBase64, digestRef.DigestStr()); err == nil {
			verified = true
			break
		}
	}
	if !verified {
		return res, fmt.Errorf("%w: signature mismatch for %s", ErrCosignVerificationFail, imageRef)
	}
	res.SignatureVerified = true

	// 2. Verify Trivy vulnerability attestation (CRITICAL == 0).
	trivy, err := v.fetcher.FetchTrivyAttestation(ctx, digestRef)
	if err != nil {
		return res, fmt.Errorf("%w: fetch Trivy attestation: %v", ErrTrivyCriticalBlock, err)
	}
	if trivy != nil {
		res.TrivyCriticalCount = trivy.CriticalCount
		res.TrivyHighCount = trivy.HighCount
		if trivy.CriticalCount > 0 {
			return res, fmt.Errorf("%w: found %d CRITICAL CVEs in %s", ErrTrivyCriticalBlock, trivy.CriticalCount, imageRef)
		}
	}

	return res, nil
}

// SimpleSigningPayload builds the canonical Cosign SimpleSigning JSON payload for an image digest.
func SimpleSigningPayload(imageRepo, digest string) ([]byte, error) {
	doc := map[string]any{
		"critical": map[string]any{
			"identity": map[string]any{
				"docker-reference": imageRepo,
			},
			"image": map[string]any{
				"docker-manifest-digest": digest,
			},
			"type": "cosign container image signature",
		},
		"optional": map[string]any{},
	}
	return json.Marshal(doc)
}

// SignPayloadECDSA signs a Cosign SimpleSigning payload with an ECDSA private key PEM (PKCS8 or EC).
// Useful for CI helpers and deterministic unit tests.
func SignPayloadECDSA(privKeyPEM, payload []byte) (string, error) {
	block, _ := pem.Decode(privKeyPEM)
	if block == nil {
		return "", errors.New("cosign: invalid private key PEM")
	}
	var ecKey *ecdsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		var ok bool
		ecKey, ok = k.(*ecdsa.PrivateKey)
		if !ok {
			return "", errors.New("cosign: PKCS8 key is not ECDSA")
		}
	} else if k, err2 := x509.ParseECPrivateKey(block.Bytes); err2 == nil {
		ecKey = k
	} else {
		return "", fmt.Errorf("cosign: parse ECDSA private key: %w", err)
	}
	sum := sha256.Sum256(payload)
	sig, err := ecdsa.SignASN1(rand.Reader, ecKey, sum[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyCosignSignature verifies a base64 Cosign signature over payload using pubKey
// and asserts that payload references expectedDigest.
func VerifyCosignSignature(pubKey crypto.PublicKey, payload []byte, sigBase64, expectedDigest string) error {
	if len(payload) == 0 || strings.TrimSpace(sigBase64) == "" {
		return ErrCosignVerificationFail
	}
	sigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigBase64))
	if err != nil {
		return fmt.Errorf("%w: decode base64: %v", ErrCosignVerificationFail, err)
	}

	// Verify payload binds to the expected immutable digest.
	if expectedDigest != "" {
		var parsed struct {
			Critical struct {
				Image struct {
					Digest string `json:"docker-manifest-digest"`
				} `json:"image"`
			} `json:"critical"`
		}
		if err := json.Unmarshal(payload, &parsed); err != nil {
			return fmt.Errorf("%w: parse SimpleSigning payload: %v", ErrCosignVerificationFail, err)
		}
		if parsed.Critical.Image.Digest != expectedDigest {
			return fmt.Errorf("%w: payload digest %q != expected %q", ErrCosignVerificationFail, parsed.Critical.Image.Digest, expectedDigest)
		}
	}

	sum := sha256.Sum256(payload)
	switch k := pubKey.(type) {
	case *ecdsa.PublicKey:
		if !ecdsa.VerifyASN1(k, sum[:], sigBytes) {
			return ErrCosignVerificationFail
		}
		return nil
	case *rsa.PublicKey:
		if err := rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sigBytes); err != nil {
			if pssErr := rsa.VerifyPSS(k, crypto.SHA256, sum[:], sigBytes, nil); pssErr != nil {
				return ErrCosignVerificationFail
			}
		}
		return nil
	case ed25519.PublicKey:
		if !ed25519.Verify(k, payload, sigBytes) {
			return ErrCosignVerificationFail
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported public key type %T", ErrInvalidPublicKey, pubKey)
	}
}

// ParsePublicKeyPEM parses a PKIX PEM public key (ECDSA, RSA, or Ed25519) from cosign-pub-key.
func ParsePublicKeyPEM(pemBytes []byte) (crypto.PublicKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, ErrInvalidPublicKey
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPublicKey, err)
	}
	return pub, nil
}

// NewCustomCATransport builds an *http.Transport trusting caPEM (aiops-root-ca-pub) over TLS 1.2+.
func NewCustomCATransport(caPEM []byte) (*http.Transport, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if len(caPEM) > 0 {
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("cosign: failed to append custom CA PEM")
		}
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
	}
	base.TLSHandshakeTimeout = 10 * time.Second
	return base, nil
}

// RemoteOCIFetcher fetches Cosign `.sig` and `.att` OCI artifacts directly from the
// self-hosted Gitea OCI registry using go-containerregistry with custom CA transport.
type RemoteOCIFetcher struct {
	Transport http.RoundTripper
	Username  string
	Password  string
}

func (f *RemoteOCIFetcher) remoteOpts(ctx context.Context) []remote.Option {
	opts := []remote.Option{remote.WithContext(ctx)}
	if f.Transport != nil {
		opts = append(opts, remote.WithTransport(f.Transport))
	}
	if f.Username != "" || f.Password != "" {
		opts = append(opts, remote.WithAuth(&authn.Basic{Username: f.Username, Password: f.Password}))
	}
	return opts
}

// CosignTagForDigest computes the standard Cosign OCI tag (`sha256-<hex>.sig` or `.att`).
func CosignTagForDigest(digestStr, suffix string) string {
	return strings.Replace(digestStr, ":", "-", 1) + suffix
}

func (f *RemoteOCIFetcher) FetchSignatures(ctx context.Context, ref name.Digest) ([]CosignSignatureArtifact, error) {
	sigTag, err := name.NewTag(fmt.Sprintf("%s:%s", ref.Context().Name(), CosignTagForDigest(ref.DigestStr(), ".sig")))
	if err != nil {
		return nil, err
	}
	img, err := remote.Image(sigTag, f.remoteOpts(ctx)...)
	if err != nil {
		return nil, err
	}
	return extractSignaturesFromImage(img)
}

func extractSignaturesFromImage(img v1.Image) ([]CosignSignatureArtifact, error) {
	manifest, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	layers, err := img.Layers()
	if err != nil {
		return nil, err
	}
	var out []CosignSignatureArtifact
	for i, desc := range manifest.Layers {
		sig := desc.Annotations[CosignSignatureAnnotation]
		if sig == "" || i >= len(layers) {
			continue
		}
		rc, err := layers[i].Uncompressed()
		if err != nil {
			continue
		}
		var buf []byte
		tmp := make([]byte, 4096)
		for {
			n, rerr := rc.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
			}
			if rerr != nil {
				break
			}
		}
		_ = rc.Close()
		out = append(out, CosignSignatureArtifact{
			Payload:         buf,
			SignatureBase64: sig,
		})
	}
	return out, nil
}

func (f *RemoteOCIFetcher) FetchTrivyAttestation(ctx context.Context, ref name.Digest) (*TrivyAttestationReport, error) {
	attTag, err := name.NewTag(fmt.Sprintf("%s:%s", ref.Context().Name(), CosignTagForDigest(ref.DigestStr(), ".att")))
	if err != nil {
		return nil, err
	}
	img, err := remote.Image(attTag, f.remoteOpts(ctx)...)
	if err != nil {
		return nil, err
	}
	layers, err := img.Layers()
	if err != nil || len(layers) == 0 {
		return nil, fmt.Errorf("no attestation layers found")
	}
	rc, err := layers[0].Uncompressed()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	var report TrivyAttestationReport
	if err := json.NewDecoder(rc).Decode(&report); err != nil {
		return nil, err
	}
	return &report, nil
}
