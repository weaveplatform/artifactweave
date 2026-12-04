package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/azure"
)

// blobServiceAddress contains no user information, query (such as a SAS), or
// fragment. Path distinguishes accounts exposed beneath a shared service host.
type blobServiceAddress struct {
	host, port, path string
}

func parseBlobServiceAddress(raw string) (blobServiceAddress, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return blobServiceAddress{}, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.Unmap().String()
	}
	port := u.Port()
	if u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443" {
		port = ""
	}
	return blobServiceAddress{host: host, port: port, path: strings.TrimRight(u.EscapedPath(), "/")}, true
}

func (a blobServiceAddress) identity() string {
	return net.JoinHostPort(a.host, a.port) + a.path
}

func azureBlobAddress(d blobDestination) (blobServiceAddress, error) {
	cfg := d.backend.Azure
	raw := cfg.Endpoint
	if cfg.EffectiveCredential() == AzureConnectionString {
		var err error
		raw, err = azure.ConnectionStringEndpoint(cfg.ConnectionString)
		if err != nil {
			return blobServiceAddress{}, fmt.Errorf("%w: cannot resolve %s.azure.connection_string", ErrInvalidValue, d.configKey)
		}
	} else if raw == "" {
		raw = azure.AccountEndpoint(cfg.Account)
	}
	addr, ok := parseBlobServiceAddress(raw)
	if !ok {
		return blobServiceAddress{}, fmt.Errorf("%w: cannot resolve %s.azure service endpoint", ErrInvalidValue, d.configKey)
	}
	if addr.port == "" && addr.path == "" {
		// The service's Azure Private Link alias points to the same account.
		for _, suffix := range []string{".blob.core.windows.net", ".blob.core.usgovcloudapi.net", ".blob.core.chinacloudapi.cn", ".blob.core.cloudapi.de"} {
			if account, ok := strings.CutSuffix(addr.host, suffix); ok {
				account = strings.TrimSuffix(account, ".privatelink")
				addr.host = strings.TrimSuffix(account, "-secondary") + suffix
				break
			}
		}
	}
	return addr, nil
}

func objectPrefixesOverlap(a, b string) bool {
	a, b = blob.ObjectPrefix(a), blob.ObjectPrefix(b)
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func validateAzureBlobPair(hot, cold blobDestination) error {
	a, b := hot.backend.Azure, cold.backend.Azure
	if a.Container == "" || a.Container != b.Container || !objectPrefixesOverlap(a.Prefix, b.Prefix) {
		return nil
	}
	hotAddr, err := azureBlobAddress(hot)
	if err != nil {
		return err
	}
	coldAddr, err := azureBlobAddress(cold)
	if err != nil {
		return err
	}
	if hotAddr == coldAddr {
		return cloudBlobConflict(hot, cold)
	}
	return nil
}

func cloudBlobConflict(hot, cold blobDestination) error {
	return fmt.Errorf("%w: %s.%s and %s.%s overlap; use separate buckets, containers, or disjoint object prefixes",
		ErrInvalidValue, hot.configKey, hot.backend.Backend, cold.configKey, cold.backend.Backend)
}

func bucketBackend(backend string) bool { return backend == "s3" || backend == "gcs" }

type bucketNamespace struct {
	bucket, prefix string
}

func (d blobDestination) bucketNamespace() bucketNamespace {
	if d.backend.Backend == "s3" {
		return bucketNamespace{d.backend.S3.Bucket, d.backend.S3.Prefix}
	}
	return bucketNamespace{d.backend.GCS.Bucket, d.backend.GCS.Prefix}
}

func validateBucketPair(hot, cold blobDestination) error {
	a, b := hot.bucketNamespace(), cold.bucketNamespace()
	if a.bucket == "" || a.bucket != b.bucket || !objectPrefixesOverlap(a.prefix, b.prefix) {
		return nil
	}
	// An omitted S3 endpoint can be supplied by the SDK's environment or
	// profile, which can also point at an S3-compatible gateway for GCS.
	if hot.implicitS3Endpoint() || cold.implicitS3Endpoint() {
		return fmt.Errorf(
			"%w: %s.%s and %s.%s may overlap; set the S3 endpoint explicitly or use distinct buckets or disjoint object prefixes",
			ErrInvalidValue, hot.configKey, hot.backend.Backend, cold.configKey, cold.backend.Backend,
		)
	}
	hotService, err := hot.bucketService()
	if err != nil {
		return err
	}
	coldService, err := cold.bucketService()
	if err != nil {
		return err
	}
	if hotService == coldService {
		return cloudBlobConflict(hot, cold)
	}
	return nil
}

func (d blobDestination) implicitS3Endpoint() bool {
	return d.backend.Backend == "s3" && d.backend.S3.Endpoint == ""
}

const publicGCSService = "google-cloud-storage"

func (d blobDestination) bucketService() (string, error) {
	if d.backend.Backend == "gcs" {
		return d.gcsBucketService()
	}
	cfg := d.backend.S3
	addr, ok := parseBlobServiceAddress(cfg.Endpoint)
	if !ok {
		return "", fmt.Errorf("%w: cannot resolve %s.s3.endpoint", ErrInvalidValue, d.configKey)
	}
	if addr.port == "" && addr.path == "" {
		if addr.host == "storage.googleapis.com" {
			// The XML interoperability endpoint serves the same buckets as GCS JSON.
			return publicGCSService, nil
		}
		if matches := awsS3Service.FindStringSubmatch(addr.host); len(matches) != 0 {
			return awsBucketPartition(matches[1]), nil
		}
		if addr.host == "s3-external-1.amazonaws.com" {
			return awsBucketPartition("us-east-1"), nil
		}
	}
	return "custom-bucket-service:" + addr.identity(), nil
}

func (d blobDestination) gcsBucketService() (string, error) {
	raw := d.backend.GCS.Endpoint
	emulator := false
	if raw == "" {
		raw = os.Getenv("STORAGE_EMULATOR_HOST")
		if raw == "" {
			return publicGCSService, nil
		}
		emulator = true
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
	}
	addr, ok := parseBlobServiceAddress(raw)
	if !ok {
		return "", fmt.Errorf("%w: cannot resolve %s.gcs.endpoint", ErrInvalidValue, d.configKey)
	}
	// The JSON API accepts an endpoint with or without its service suffix.
	// The SDK replaces an emulator's path with that suffix.
	addr.path = strings.TrimSuffix(addr.path, "/storage/v1")
	if emulator {
		addr.path = ""
	}
	if addr.port == "" && addr.path == "" {
		switch addr.host {
		case "storage.googleapis.com", "storage.mtls.googleapis.com", "www.googleapis.com":
			return publicGCSService, nil
		}
	}
	return "custom-bucket-service:" + addr.identity(), nil
}

var awsS3Service = regexp.MustCompile(
	`^s3(?:-fips)?(?:[.-](?:dualstack[.])?([a-z]{2}(?:-[a-z0-9]+)+-[0-9]+))?[.](?:amazonaws[.]com(?:[.]cn)?|api[.]aws|api[.]amazonwebservices[.]com[.]cn)$`,
)

// Bucket names are unique within an AWS partition. Credentials and endpoint
// regions don't split a bucket into separate namespaces.
func awsBucketPartition(region string) string {
	for _, prefix := range []string{"cn-", "us-gov-", "us-iso-", "us-isob-", "eu-isoe-", "us-isof-", "eusc-"} {
		if strings.HasPrefix(region, prefix) {
			return "aws-s3-" + prefix
		}
	}
	return "aws-s3"
}
