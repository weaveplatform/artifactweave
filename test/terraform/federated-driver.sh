# Additional owned instances for the federated provider scenario. The primary
# fixture and its provider credentials continue to belong to run.sh.
peer_servers=()
peer_forwarders=()
peer_dirs=()
peer_coverage=()
peer_https_dirs=()

# exec preserves the background PID which cleanup signals and waits on.
launch_fixture() {
	if [ -n "${TERRAFORM_PEER_CERT:-}" ]; then export SSL_CERT_FILE="$TERRAFORM_PEER_CERT"; fi
	if [ -n "${TERRAFORM_IMAGE:-}" ]; then
		exec "$work/imagefixture" launch "$1" "$2"
	fi
	exec python3 -I "$here/fixture-server.py" launch "$1" "$2" "$3"
}

fixture_owner() {
	if [ -n "${TERRAFORM_IMAGE:-}" ]; then
		# A missing image marker must never authorize the Docker client's PID.
		[ -f "$1/container" ] && "$work/imagefixture" pid "$1" "$2"
	else
		echo "$2"
	fi
}

remove_fixture_container() {
	local name remaining
	[ -f "$1/container" ] || return 0
	read -r name <"$1/container" || return 1
	remaining=$(docker ps -a --filter "name=^/${name}$" --format '{{.Names}}') || return 1
	if [ "$remaining" = "$name" ]; then docker rm -f "$name" >/dev/null; fi
}

federated_prepare() {
	unset TERRAFORM_PEER_CERT
	if printf '%s\n' "${scenarios[@]}" | grep -qx deploy/artifactweave/terraform/federated-repositories; then
		if [ ! -x "$work/imagefixture" ]; then
			if [ -n "${GOCOVERDIR:-}" ]; then
				mkdir -p "$GOCOVERDIR"
				(cd "$root" && go build -cover -covermode=atomic -o "$work/imagefixture" ./test/terraform/imagefixture)
			else
				(cd "$root" && go build -o "$work/imagefixture" ./test/terraform/imagefixture)
			fi
		fi
		"$work/imagefixture" certificate "$work"
		# Assigned before the read so a failed selection stops the driver
		# here; a process substitution would hide its exit status.
		fixture_ports=$("$work/imagefixture" ports 5 "$port")
		read -r peer_port_one peer_port_two tls_port_primary tls_port_one tls_port_two <<<"$fixture_ports"
		TERRAFORM_FIXTURE_ORIGINS=$("$work/imagefixture" origins "$tls_port_primary" "$tls_port_one" "$tls_port_two")
		export TERRAFORM_FIXTURE_ORIGINS TERRAFORM_PEER_CERT="$work/peer.pem"
	fi
}

require_federated_servers() {
	if [ ${#peer_servers[@]} -eq 0 ]; then return; fi
	local pid path
	for pid in "${peer_servers[@]}" ${peer_forwarders[@]+"${peer_forwarders[@]}"}; do
		kill -0 "$pid" 2>/dev/null || { echo "Federated fixture child exited" >&2; exit 1; }
	done
	for path in ${peer_https_dirs[@]+"${peer_https_dirs[@]}"}; do
		[ ! -f "$path/https.ready.failed" ] || { echo "Federated HTTPS frontend quarantined" >&2; exit 1; }
	done
	for path in ${peer_dirs[@]+"${peer_dirs[@]}"}; do
		[ ! -f "$path/forwarder.failed" ] || { echo "Federated fixture frontend quarantined" >&2; exit 1; }
	done
}

start_federated_fixture() {
	local number=$1 public_port=$2 fixture coverage pid backend owner frontend= deadline
	fixture="$work/federation-peer-$number"
	coverage="$work/federation-cover-$number"
	mkdir -p "$fixture" "$coverage"
	if [ -z "${TERRAFORM_IMAGE:-}" ]; then ln "$work/artifactweave" "$fixture/artifactweave"; fi
	launch_fixture "$fixture" "$public_port" "$coverage" >"$fixture/server.log" 2>&1 &
	pid=$!
	peer_servers+=("$pid")
	peer_dirs+=("$fixture")
	peer_coverage+=("$coverage")
	deadline=$((SECONDS + 10))
	while [ "$SECONDS" -lt "$deadline" ]; do
		require_server
		if backend=$(python3 -I "$here/fixture-server.py" address "$fixture/server.log"); then
			if [ -z "$frontend" ] && owner=$(fixture_owner "$fixture" "$pid"); then
				python3 -I "$here/fixture-server.py" forward "$owner" "$backend" "$public_port" "$fixture/forwarder.ready" >"$fixture/forwarder.log" 2>&1 &
				frontend=$!
				peer_forwarders+=("$frontend")
			fi
			if [ -f "$fixture/forwarder.ready" ] && command curl --noproxy '*' --max-time 2 -fs "http://127.0.0.1:$public_port/artifactory/api/v1/system/readiness" >/dev/null; then
				require_server
				return
			fi
		fi
		sleep .1
	done
	echo "Federated fixture failed its owned-listener readiness check" >&2
	exit 1
}

federated_cleanup() {
	if [ ${#peer_servers[@]} -eq 0 ]; then return; fi
	local pid path result=0 joined
	for pid in ${peer_forwarders[@]+"${peer_forwarders[@]}"} "${peer_servers[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
	for pid in ${peer_forwarders[@]+"${peer_forwarders[@]}"} "${peer_servers[@]}"; do wait "$pid" || result=1; done
	for path in ${peer_dirs[@]+"${peer_dirs[@]}"}; do
		if [ -n "${TERRAFORM_IMAGE:-}" ]; then remove_fixture_container "$path" || result=1; fi
		if [ "$result" -ne 0 ]; then tail -n 80 "$path/server.log" >&2; fi
	done
	if [ -n "${TERRAFORM_IMAGE:-}" ]; then return "$result"; fi
	# Each runtime emits into its own directory. Collection finishes before
	# run.sh stops the primary server and its coverage runtime writes.
	joined=$(IFS=,; echo "${peer_coverage[*]}")
	go tool covdata merge -i="$joined" -o="${GOCOVERDIR:-$work/cover}" || result=1
	return "$result"
}

start_federated_https() {
	local fixture=$1 port=$2 pid=$3 backend owner deadline
	backend=$(python3 -I "$here/fixture-server.py" address "$fixture/server.log") || return 1
	owner=$(fixture_owner "$fixture" "$pid") || return 1
	"$work/imagefixture" https-forward "$work" "$owner" "$backend" "$port" "$fixture/https.ready" >"$fixture/https.log" 2>&1 &
	peer_forwarders+=("$!")
	peer_https_dirs+=("$fixture")
	deadline=$((SECONDS + 10))
	while [ "$SECONDS" -lt "$deadline" ]; do
		require_server
		if [ -f "$fixture/https.ready" ] && command curl --noproxy '*' --cacert "$TERRAFORM_PEER_CERT" --max-time 2 -fs "https://127.0.0.1:$port/artifactory/api/v1/system/readiness" >/dev/null; then return 0; fi
		sleep .1
	done
	echo "Federated HTTPS frontend did not prove readiness" >&2
	return 1
}

apply_federated_repositories() {
	start_federated_fixture 1 "$peer_port_one"
	start_federated_fixture 2 "$peer_port_two"
	start_federated_https "$work" "$tls_port_primary" "$server"
	start_federated_https "${peer_dirs[0]}" "$tls_port_one" "${peer_servers[0]}"
	start_federated_https "${peer_dirs[1]}" "$tls_port_two" "${peer_servers[1]}"
	export TF_VAR_url="https://127.0.0.1:$tls_port_primary"
	export P13_MEMBERS_FILE="$work/federation-members.json" P13_LEDGER="$work/p13-steps.jsonl" \
		P13_SERVER_LOG="$work/server.log" P13_UNPAIRED_RESULT="$work/p13-unpaired.json" TF_VAR_name_prefix=tf-fed
	"$work/imagefixture" federation setup "$dir"
	for revision in 1 2; do
		export TF_VAR_description="Three-member federation revision $revision"
		tf apply -auto-approve
		python3 -I "$here/check-p13.py" --step "apply-$revision"
		tf apply -refresh-only -auto-approve
		tf plan -detailed-exitcode
		python3 -I "$here/check-p13.py" --step "plan-$revision"
		"$work/imagefixture" federation check "$revision"
		require_server
	done
	cp "$here/federated-unpaired.tf.in" "$dir/unpaired.tf"
	tf plan -no-color -out="$work/unpaired.plan"
	if tf apply -no-color "$work/unpaired.plan" >"$work/unpaired-apply.log" 2>&1; then
		echo "Unpaired member create unexpectedly succeeded" >&2; exit 1
	fi
	tf state list >"$work/unpaired-state.txt"
	"$work/imagefixture" federation unpaired "$work/unpaired-apply.log" "$work/unpaired-state.txt"
	rm "$dir/unpaired.tf"
}
