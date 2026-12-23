package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, syscall.Exec); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer, replace func(string, []string, []string) error) error {
	if len(args) > 0 {
		switch args[0] {
		case "certificate":
			if len(args) == 2 {
				return fixtureCertificate(args[1])
			}
		case "https-forward":
			if len(args) == 6 {
				return httpsForward(args[1], args[2], args[3], args[4], args[5])
			}
		case "ports":
			if len(args) >= 2 {
				return fixturePorts(out, args[1], args[2:], ephemeralRange)
			}
		case "origins":
			if len(args) == 4 {
				origins, err := fixtureOrigins(args[1:])
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(out, origins)
				return err
			}
		case "evidence":
			if len(args) == 3 {
				return addFixtureInputs(args[1], args[2])
			}
		case "federation":
			return federation(args[1:])
		}
	}
	if len(args) != 3 {
		return errors.New("usage: imagefixture launch <work> <port> | pid <work> <launcher-pid>")
	}
	switch args[0] {
	case "launch":
		return launch(args[1], args[2], replace)
	case "pid":
		pid, err := serverPID(args[1], args[2])
		if err == nil {
			_, err = fmt.Fprintln(out, pid)
		}
		return err
	default:
		return fmt.Errorf("unknown imagefixture command %q", args[0])
	}
}

func positivePID(value string) (int, error) {
	pid, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || pid <= 0 {
		return 0, errors.New("missing running fixture PID")
	}
	return pid, nil
}

func serverPID(work, launcher string) (int, error) {
	name, err := os.ReadFile(filepath.Join(work, "container"))
	if errors.Is(err, os.ErrNotExist) {
		return positivePID(launcher)
	}
	if err != nil {
		return 0, err
	}
	data, err := exec.Command("docker", "inspect", "--format", "{{.State.Pid}}", strings.TrimSpace(string(name))).Output()
	if err != nil {
		return 0, fmt.Errorf("inspect fixture container: %w", err)
	}
	return positivePID(string(data))
}

func writeExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func launch(work, port string, replace func(string, []string, []string) error) error {
	image := os.Getenv("TERRAFORM_IMAGE")
	if image == "" {
		return errors.New("imagefixture launch requires TERRAFORM_IMAGE")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return err
	}
	work, err = filepath.Abs(work)
	if err != nil {
		return err
	}
	data := filepath.Join(work, "data")
	// Both mounts use the same absolute paths on the host and in the
	// container so the existing SQLite and blob checkers see the live files.
	config := map[string]any{
		"data_dir":   data,
		"database":   map[string]string{"driver": "sqlite", "dsn": filepath.Join(data, "artifactweave.db")},
		"blob":       map[string]any{"backend": "fs", "fs": map[string]string{"root": filepath.Join(data, "blobs")}},
		"cold_blob":  map[string]string{"backend": ""},
		"master_key": "terraform-master-key-0123456789abcdef0123456789abcdef",
		"bootstrap":  map[string]string{"admin_password": "terraform-admin"},
		"token":      map[string]bool{"allow_basic_auth": true},
		"api":        map[string]string{"budget_timeout": "5s"},
		"log":        map[string]string{"format": "json", "level": "info"},
	}
	if origins := os.Getenv("TERRAFORM_FIXTURE_ORIGINS"); origins != "" {
		config["remote"] = map[string]json.RawMessage{"allowed_private_origins": json.RawMessage(origins)}
	}
	body, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if err := os.Mkdir(data, 0o700); err != nil {
		return err
	}
	path := filepath.Join(work, "artifactweave.json")
	if err := writeExclusive(path, body); err != nil {
		return err
	}
	name := "artifactweave-terraform-" + strings.ToLower(rand.Text())
	if err := writeExclusive(filepath.Join(work, "container"), []byte(name+"\n")); err != nil {
		return err
	}
	args := []string{
		"docker", "run", "--rm", "--pull=never", "--name", name, "--network", "host",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", data + ":" + data, "-v", path + ":" + path + ":ro",
	}
	if cert := os.Getenv("TERRAFORM_PEER_CERT"); cert != "" {
		args = append(args, "--mount", "type=bind,src="+cert+",dst=/tmp/artifactweave-peer.pem,readonly", "--env", "SSL_CERT_FILE=/tmp/artifactweave-peer.pem")
	}
	args = append(args, image, "serve", "--config", path, "--listen", "127.0.0.1:0", "--base-url", "http://127.0.0.1:"+port)
	var env []string
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "ARTIFACTWEAVE_") && !strings.HasPrefix(item, "GOCOVERDIR=") {
			env = append(env, item)
		}
	}
	return replace(docker, args, env)
}
