#!/usr/bin/env bash
set -eEuo pipefail
umask 077
export GOWORK=off

items() {
  cat <<'ITEMS'
SMK-01|Image identity
SMK-02|First start as shipped
SMK-03|Admin token
SMK-04|Generic repository and build-info (M1)
SMK-05|Docker push and pull (M2)
SMK-06|npm through local, remote and virtual (M2, M3)
SMK-07|Maven through local, remote and virtual (M2, M3)
SMK-08|Go through local, remote and virtual (M2, M3)
SMK-09|PyPI through local, remote and virtual (M3)
SMK-10|Terraform apply of one scenario (M1)
SMK-11|Graceful stop and restart with data intact
SMK-12|Signature and platforms (published image only)
ITEMS
}
usage() { echo 'usage: run.sh --list | [--expect-version V] [--published V] <image>' >&2; exit 2; }
missing() { echo "smoke: missing $1" >&2; exit 2; }
if [[ $# = 1 && $1 = --list ]]; then items | tr '|' '\t'; exit 0; fi
expected=
published=
while [[ $# -gt 1 ]]; do
  [[ -n $2 && $2 != -* ]] || usage
  case "$1" in
    --expect-version) expected=$2 ;;
    --published) published=$2 ;;
    *) usage ;;
  esac
  shift 2
done
[[ $# = 1 && -n $1 && $1 != -* ]] || usage
image=$1
if [[ -n $published ]]; then
  [[ -z $expected || $expected = "$published" ]] || usage
  expected=$published
fi

for name in ARTIFACTWEAVE_JF_BIN ARTIFACTWEAVE_TERRAFORM_BIN; do
  [[ -f ${!name:-} && -x ${!name:-} ]] || missing "$name"
done
if [[ -n $published ]]; then
  [[ -f ${ARTIFACTWEAVE_COSIGN_BIN:-} && -x ${ARTIFACTWEAVE_COSIGN_BIN:-} ]] || missing ARTIFACTWEAVE_COSIGN_BIN
fi
if ! (export PATH="$(dirname "$ARTIFACTWEAVE_TERRAFORM_BIN"):$PATH"; [[ $(command -v terraform) -ef $ARTIFACTWEAVE_TERRAFORM_BIN ]]); then
  missing ARTIFACTWEAVE_TERRAFORM_BIN
fi
for name in docker go python3 openssl curl jq perl zip; do command -v "$name" >/dev/null || missing "$name"; done
if [[ -n $published ]]; then docker buildx version >/dev/null 2>&1 || missing "docker buildx"; fi
for name in ARTIFACTWEAVE_NODE_IMAGE ARTIFACTWEAVE_MAVEN_IMAGE ARTIFACTWEAVE_PYTHON_IMAGE; do
  [[ -n ${!name:-} ]] && docker image inspect "${!name}" >/dev/null 2>&1 || missing "$name"
done
[[ -d ${ARTIFACTWEAVE_MAVEN_TOOLS:-}/objects && -n ${ARTIFACTWEAVE_MAVEN_TOOLS:-} ]] || missing ARTIFACTWEAVE_MAVEN_TOOLS

root=$(cd "$(dirname "$0")/../.." && pwd)
owned=
if [[ -z ${SMOKE_WORK:-} ]]; then SMOKE_WORK=$(mktemp -d); owned=true; fi
mkdir -p "$SMOKE_WORK"
SMOKE_WORK=$(cd "$SMOKE_WORK" && pwd)
work=$(mktemp -d "$SMOKE_WORK/run.XXXXXXXX")
results="$SMOKE_WORK/result.txt"
: > "$results"
network=
main=
upstream=
mainvol=
upstreamvol=
relay=
registry_tag=
active=
reason=
passed=0
na=0

report() { printf 'smoke: %s\n' "$*" | tee -a "$results"; }
finish() {
  status=$?
  trap - EXIT INT TERM ERR
  set +e
  if [[ -n $relay ]]; then kill "$relay" 2>/dev/null; wait "$relay" 2>/dev/null; fi
  for role in main upstream; do
    id=${!role}
    if [[ -n $id ]]; then
      docker logs "$id" >"$SMOKE_WORK/$role.log" 2>&1
      if [[ $status != 0 ]]; then tail -n 200 "$SMOKE_WORK/$role.log" >&2; fi
      docker rm -fv "$id" >/dev/null || status=1
    fi
  done
  for vol in "$mainvol" "$upstreamvol"; do
    if [[ -n $vol ]]; then docker volume rm "$vol" >/dev/null || status=1; fi
  done
  if [[ -n $network ]]; then
    # A disconnected foreground docker client can leave its container running.
    for id in $(docker ps -aq --filter "label=artifactweave.smoke.network=$network"); do
      docker rm -fv "$id" >/dev/null || status=1
    done
    docker network rm "$network" >/dev/null || status=1
  fi
  if [[ -n $registry_tag ]]; then
    docker --config "$work/docker-config" logout "127.0.0.1:$main_port" >/dev/null || status=1
  fi
  if [[ -n $registry_tag ]] && docker image inspect "$registry_tag" >/dev/null 2>&1; then
    docker image rm "$registry_tag" >/dev/null || status=1
  fi
  if [[ $status != 0 ]]; then
    [[ -z $active ]] || report "$active FAIL ${reason:-command failed}"
    echo "smoke: retained $SMOKE_WORK" >&2
    report "$passed passed, 1 failed, $na not applicable"
    exit 1
  fi
  report "$passed passed, 0 failed, $na not applicable"
  if [[ -n $owned ]]; then rm -rf "$SMOKE_WORK"; fi
}
trap 'reason="${reason:-assertion failed} at run.sh:$LINENO"' ERR
trap finish EXIT
trap 'exit 1' INT TERM

# Emit a specific assertion on failure without logging a command containing credentials.
check() { reason=$1; shift; "$@"; reason=; }
free_port() {
  perl -MIO::Socket::INET -e 'my $s=IO::Socket::INET->new(LocalAddr=>"127.0.0.1",LocalPort=>0,Listen=>1) or die $!; print $s->sockport;'
}
ready() {
  local url=$1 status tick deadline=$((SECONDS+60))
  while ((SECONDS < deadline)); do
    tick=$SECONDS
    status=$(curl --noproxy '*' --max-time 1 -s -o "$work/probe.json" -w '%{http_code}' "$url/artifactory/api/v1/system/readiness") || status=
    if ((SECONDS < deadline)) && [[ $status = 200 ]] && jq -e '. == {"code":"OK"}' "$work/probe.json" >/dev/null; then return 0; fi
    if ((SECONDS == tick)); then sleep 1; fi
  done
  return 1
}
http_status() {
  local expected_code=$1 path=$2
  shift 2
  [[ $(curl -sS -o "$work/response" -w '%{http_code}' "$@" "$path") = "$expected_code" ]]
}
identity() {
  docker image inspect "$image" | jq -e '.[0].Config |
    .User == "nonroot:nonroot" and .WorkingDir == "/data" and (.ExposedPorts | has("8081/tcp")) and
    .Entrypoint == ["/usr/local/bin/artifactweave"] and .Cmd == ["serve","--config","/etc/artifactweave/artifactweave.yaml"]' >/dev/null
  local output version_pattern
  local timestamp='[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})'
  version_pattern="^artifactweave ([^ ]+) \\(([0-9a-f]{40}), $timestamp\\)$"
  output=$(docker run --rm "$image" version)
  [[ $output =~ $version_pattern ]]
  [[ ${BASH_REMATCH[1]} != devel && ( -z $expected || ${BASH_REMATCH[1]} = "$expected" ) ]]
}
start_server() {
  local alias=$1 volume=$2 config=$3 port=$4 password=$5
  ARTIFACTWEAVE_MASTER_KEY="v1:$(openssl rand -base64 32)" ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD="$password" \
    docker run -d --network "$network" --network-alias "$alias" --mount "type=volume,src=$volume,dst=/data" \
      --mount "type=bind,src=$config,dst=/etc/artifactweave/artifactweave.yaml,readonly" \
      -e ARTIFACTWEAVE_MASTER_KEY -e ARTIFACTWEAVE_BOOTSTRAP_ADMIN_PASSWORD -p "127.0.0.1:$port:8081" "$image"
}
start() {
  network=$(docker network create "aw-smoke-$(openssl rand -hex 8)")
  mainvol=$(docker volume create)
  upstreamvol=$(docker volume create)
  printf 'remote:\n  allowed_private_origins: ["http://upstream:8081"]\n' > "$work/main.yaml"
  printf '{}\n' > "$work/upstream.yaml"
  chmod 644 "$work/main.yaml" "$work/upstream.yaml"
  main_port=$(free_port)
  main_password=$(openssl rand -hex 24)
  upstream_password=$(openssl rand -hex 24)
  main=$(start_server artifactweave "$mainvol" "$work/main.yaml" "$main_port" "$main_password")
  upstream_port=$(free_port)
  upstream=$(start_server upstream "$upstreamvol" "$work/upstream.yaml" "$upstream_port" "$upstream_password")
  base="http://127.0.0.1:$main_port"
  upstream_base="http://127.0.0.1:$upstream_port"
  for url in "$base" "$upstream_base"; do
    check 'readiness did not return OK within 60 seconds' ready "$url"
    check 'ping status' http_status 200 "$url/artifactory/api/system/ping"
    [[ $(cat "$work/response") = OK ]]
    check 'liveness status' http_status 200 "$url/artifactory/api/v1/system/liveness"
    jq -e '. == {"code":"OK"}' "$work/response" >/dev/null
    check 'router health' http_status 200 "$url/router/api/v1/system/health"
  done
}
mint() {
  curl -fsS -u "admin:$2" -d 'username=admin&scope=applied-permissions/admin' "$1/artifactory/api/security/token" |
    jq -er 'select(.scope | split(" ") | index("applied-permissions/admin")) | .access_token | select(length > 0)'
}
admin_token() {
  main_token=$(mint "$base" "$main_password")
  upstream_token=$(mint "$upstream_base" "$upstream_password")
  unset main_password upstream_password
  check 'token rejected' http_status 200 "$base/artifactory/api/system/version" -H "Authorization: Bearer $main_token"
  check 'anonymous version status' http_status 401 "$base/artifactory/api/system/version"
}
repo() {
  local host=$1 token=$2 key=$3 body=$4
  curl -fsS -X PUT -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    --data-binary "$body" "$host/artifactory/api/repositories/$key" >/dev/null
}
local_repo() {
  repo "$1" "$2" "$3-local" "$(jq -nc --arg f "$3" '{rclass:"local",packageType:$f}')"
}
package_repos() {
  local f=$1 path=$2 body
  local_repo "$base" "$main_token" "$f"
  local_repo "$upstream_base" "$upstream_token" "$f"
  body=$(jq -nc --arg f "$f" --arg url "http://upstream:8081/artifactory/$path" --arg pw "$upstream_token" \
    '{rclass:"remote",packageType:$f,url:$url,username:"admin",password:$pw} +
    (if $f=="pypi" then {pyPIRegistryUrl:$url} else {} end)')
  repo "$base" "$main_token" "$f-remote" "$body"
  repo "$base" "$main_token" "$f-virtual" "$(jq -nc --arg f "$f" '{rclass:"virtual",packageType:$f,repositories:[($f+"-local"),($f+"-remote")]}')"
}
jf_config() {
  local name=$1 url=$2 token=$3
  "$ARTIFACTWEAVE_JF_BIN" c add "$name" --url "$url/" --artifactory-url "$url/artifactory/" \
    --access-token "$token" --interactive=false
}
jf_rt() { "$ARTIFACTWEAVE_JF_BIN" rt "$@" --server-id=main; }
search_count() {
  local count=$1
  shift
  jf_rt s "$@" | jq -e --argjson count "$count" 'length == $count' >/dev/null
}
generic() {
  export JFROG_CLI_HOME_DIR="$work/jfrog" JFROG_CLI_OFFER_CONFIG=false CI=true
  export JFROG_CLI_REPORT_USAGE=false JFROG_CLI_AVOID_NEW_VERSION_WARNING=true
  jf_config main "$base" "$main_token"
  local_repo "$base" "$main_token" generic
  mkdir "$work/generic"
  openssl rand 2048 >"$work/generic/keep.bin"
  openssl rand 128 >"$work/generic/second.bin"
  (
    cd "$work/generic"
    jf_rt ping
    jf_rt u keep.bin generic-local/keep/ --flat --fail-no-op --build-name=smoke --build-number=1
    jf_rt u second.bin generic-local/files/ --flat --fail-no-op --build-name=smoke --build-number=1
    search_count 2 'generic-local/*'
    jf_rt dl 'generic-local/*' downloads/ --flat --fail-no-op
    cmp keep.bin downloads/keep.bin
    cmp second.bin downloads/second.bin
    jf_rt cp generic-local/files/second.bin generic-local/copied/ --flat --fail-no-op
    search_count 1 generic-local/copied/second.bin
    jf_rt mv generic-local/copied/second.bin generic-local/moved/ --flat --fail-no-op
    search_count 0 generic-local/copied/second.bin
    search_count 1 generic-local/moved/second.bin
    jf_rt sp generic-local/moved/second.bin smoke=green --fail-no-op
    search_count 1 generic-local/moved/second.bin --props smoke=green
    jf_rt bp smoke 1
    check 'build-info readback' http_status 200 "$base/artifactory/api/build/smoke/1" -H "Authorization: Bearer $main_token"
    jf_rt del generic-local/moved/second.bin --quiet --fail-no-op
    search_count 0 generic-local/moved/second.bin
  )
}
docker_roundtrip() {
  local_repo "$base" "$main_token" docker
  local tag="127.0.0.1:$main_port/docker-local/smoke/app:1"
  if docker image inspect "$tag" >/dev/null 2>&1; then
    reason='local Docker image tag already exists'
    return 1
  fi
  registry_tag=$tag
  mkdir "$work/docker-context" "$work/docker-config"
  # A nonempty auths map keeps Docker from selecting a user's default credential helper.
  printf '{"auths":{"127.0.0.1:%s":{}}}\n' "$main_port" >"$work/docker-config/config.json"
  printf 'FROM scratch\nCOPY payload /payload\n' >"$work/docker-context/Dockerfile"
  openssl rand 64 >"$work/docker-context/payload"
  docker build -t "$registry_tag" "$work/docker-context"
  built_id=$(docker image inspect --format '{{.Id}}' "$registry_tag")
  printf '%s' "$main_token" | docker --config "$work/docker-config" login -u admin --password-stdin "127.0.0.1:$main_port"
  docker --config "$work/docker-config" push "$registry_tag"
  pull_back
}
pull_back() {
  docker image rm "$registry_tag" >/dev/null
  docker --config "$work/docker-config" pull "$registry_tag"
  [[ $(docker image inspect --format '{{.Id}}' "$registry_tag") = "$built_id" ]]
}

# The clients write their own caches into a fresh bind mount as the runner user.
# Only the current client's state is visible inside its container.
client() {
  local img=$1 dir=$2
  shift 2
  docker run --rm --label "artifactweave.smoke.network=$network" --network "$network" --user "$(id -u):$(id -g)" \
    -v "$dir:/work" -w /work -e HOME=/work/home "$@" "$img" /bin/sh -eu
}
npm_client() {
  local dir=$1 host=$2 which=$3 token=$4
  shift 4
  mkdir -p "$dir/home"
  printf 'registry=http://%s:8081/artifactory/api/npm/%s/\n//%s:8081/artifactory/api/npm/%s/:_authToken=%s\naudit=false\nfund=false\nfetch-retries=0\n' \
    "$host" "$which" "$host" "$which" "$token" > "$dir/.npmrc"
  printf '%s\n' "$*" | client "$ARTIFACTWEAVE_NODE_IMAGE" "$dir" -i -e NPM_CONFIG_USERCONFIG=/work/.npmrc
}
npm_publish() {
  local suffix=$1 host=$2 token=$3
  local dir="$work/npm-source-$suffix"
  mkdir -p "$dir/producer"
  printf '{"name":"aw-smoke-%s","version":"1.0.0"}\n' "$suffix" > "$dir/producer/package.json"
  openssl rand 128 > "$dir/producer/payload.bin"
  npm_client "$dir" "$host" npm-local "$token" 'npm publish ./producer'
}
npm_install() {
  local which=$1
  shift
  local dir packages= suffix
  dir=$(mktemp -d "$work/npm-install.XXXXXXXX")
  for suffix in "$@"; do packages="$packages aw-smoke-$suffix@1.0.0"; done
  npm_client "$dir" artifactweave "$which" "$main_token" "npm install --ignore-scripts $packages"
  for suffix in "$@"; do
    compare_sha "$work/npm-source-$suffix/producer/payload.bin" "$dir/node_modules/aw-smoke-$suffix/payload.bin"
  done
}
compare_sha() {
  local before after
  before=$(openssl dgst -sha256 -r "$1")
  after=$(openssl dgst -sha256 -r "$2")
  [[ ${before%% *} = "${after%% *}" ]]
}
npm_smoke() {
  package_repos npm api/npm/npm-local
  npm_publish a artifactweave "$main_token"
  npm_publish b upstream "$upstream_token"
  npm_install npm-local a
  npm_install npm-remote b
  npm_install npm-virtual a b
}

maven_client() {
  local dir=$1 token=$2
  shift 2
  mkdir -p "$dir/home"
  cat > "$dir/settings.xml" <<SETTINGS
<settings><servers><server><id>aw</id><username>admin</username><password>$token</password></server></servers>
<mirrors><mirror><id>maven-default-http-blocker</id><mirrorOf>external:*,!aw</mirrorOf><blocked>true</blocked><url>http://127.0.0.1:9/blocked</url></mirror></mirrors></settings>
SETTINGS
  # Start with the verified build tools only. Neither published package is in this seed.
  printf 'cp -R /tools /work/m2\n%s\n' "$*" | client "$ARTIFACTWEAVE_MAVEN_IMAGE" "$dir" -i \
    -v "$work/maven-tools:/tools:ro" -e MAVEN_CONFIG=/work/home/.m2 -e MAVEN_OPTS=-Duser.home=/work/home
}
maven_smoke() {
  local suffix host token dir which targets coord opts
  package_repos maven maven-local
  python3 -I "$root/test/acceptance/clients/maven-tools.py" seed --cache "$ARTIFACTWEAVE_MAVEN_TOOLS" --repository "$work/maven-tools"
  opts='-B -s /work/settings.xml -Dmaven.repo.local=/work/m2'
  for suffix in a b; do
    dir="$work/maven-source-$suffix"
    host=artifactweave; token=$main_token
    if [[ $suffix = b ]]; then host=upstream; token=$upstream_token; fi
    cp -R "$root/test/acceptance/testdata/maven/lib" "$dir"
    sed "s|<artifactId>lib</artifactId>|<artifactId>lib-$suffix</artifactId>|" "$dir/pom.xml" >"$dir/pom.new"
    mv "$dir/pom.new" "$dir/pom.xml"
    maven_client "$dir" "$token" "mvn $opts package org.apache.maven.plugins:maven-deploy-plugin:3.1.3:deploy -DaltDeploymentRepository=aw::http://$host:8081/artifactory/maven-local"
  done
  for which in local remote virtual; do
    targets=a
    case "$which" in remote) targets=b ;; virtual) targets='a b' ;; esac
    dir=$(mktemp -d "$work/maven-install.XXXXXXXX")
    local commands=
    for suffix in $targets; do
      coord="org.acme.smoke:lib-$suffix:1.0.0"
      commands="$commands
mvn $opts -C org.apache.maven.plugins:maven-dependency-plugin:3.8.1:get -Dartifact=$coord -Dtransitive=false -DremoteRepositories=aw::default::http://artifactweave:8081/artifactory/maven-$which"
    done
    maven_client "$dir" "$main_token" "$commands"
    for suffix in $targets; do
      compare_sha "$work/maven-source-$suffix/target/lib-$suffix-1.0.0.jar" \
        "$dir/m2/org/acme/smoke/lib-$suffix/1.0.0/lib-$suffix-1.0.0.jar"
    done
  done
}

go_publish() {
  local id=$1 suffix=$2 dir="$work/go-source-$2"
  mkdir "$dir"
  printf 'module example.com/acme/smoke-%s\n\ngo 1.22\n' "$suffix" >"$dir/go.mod"
  printf 'package smoke\n' >"$dir/smoke.go"
  openssl rand 128 >"$dir/payload.bin"
  (
    cd "$dir"
    export GOTOOLCHAIN=local GOPROXY=off GOWORK=off GOENV=off
    "$ARTIFACTWEAVE_JF_BIN" go-config --server-id-resolve "$id" --server-id-deploy "$id" \
      --repo-resolve go-local --repo-deploy go-local
    "$ARTIFACTWEAVE_JF_BIN" gp v1.0.0
  )
}
go_install() {
  local which=$1 dir suffix installed
  shift
  dir=$(mktemp -d "$work/go-install.XXXXXXXX")
  (
    cd "$dir"
    export GOPROXY="https://$tls_address/artifactory/api/go/$which" GONOSUMDB='example.com/acme/*'
    export GONOPROXY='' GOPRIVATE='' GOTOOLCHAIN=local GOENV=off GOWORK=off
    export GOPATH="$dir/path" GOMODCACHE="$dir/mod" GOCACHE="$dir/cache" SSL_CERT_FILE="$work/cert.pem"
    export NETRC="$dir/netrc" GOAUTH=netrc
    printf 'machine %s login admin password %s\n' "$tls_address" "$main_token" >"$NETRC"
    for suffix in "$@"; do
      # The driver removes this private module cache after a successful run.
      go mod download -modcacherw -json "example.com/acme/smoke-$suffix@v1.0.0" >"$dir/download.json"
      installed=$(jq -er '.Dir' "$dir/download.json")
      compare_sha "$work/go-source-$suffix/payload.bin" "$installed/payload.bin"
    done
  )
}
go_smoke() {
  package_repos go api/go/go-local
  repo "$base" "$main_token" go-remote-virtual '{"rclass":"virtual","packageType":"go","repositories":["go-remote"]}'
  go build -o "$work/tls-front" "$root/test/smoke/tls-front/main.go"
  openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=127.0.0.1 \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$work/key.pem" -out "$work/cert.pem" 2>"$work/tls-key.log"
  "$work/tls-front" 0 "127.0.0.1:$main_port" "$work/cert.pem" "$work/key.pem" "$work/relay.ready" &
  relay=$!
  local i
  for ((i=0; i<60; i++)); do
    [[ ! -s $work/relay.ready ]] || break
    kill -0 "$relay"
    sleep 1
  done
  tls_address=$(cat "$work/relay.ready")
  jf_config upstream "$upstream_base" "$upstream_token"
  go_publish main a
  go_publish upstream b
  go_install go-local a
  go_install go-remote-virtual b
  go_install go-virtual a b
}

wheel() {
  local name=$1 dir=$2
  local info="$name-1.0.0.dist-info"
  mkdir -p "$dir/files/$name" "$dir/files/$info" "$dir/dist"
  (
    cd "$dir/files"
    openssl rand 128 >"$name/payload.bin"
    printf 'Metadata-Version: 2.1\nName: %s\nVersion: 1.0.0\n\n' "$name" >"$info/METADATA"
    printf 'Wheel-Version: 1.0\nGenerator: smoke\nRoot-Is-Purelib: true\nTag: py3-none-any\n' >"$info/WHEEL"
    local file digest size
    for file in "$name/payload.bin" "$info/METADATA" "$info/WHEEL"; do
      digest=$(openssl dgst -sha256 -binary "$file" | openssl base64 -A | tr '+/' '-_' | tr -d '=')
      size=$(wc -c <"$file" | tr -d ' ')
      printf '%s,sha256=%s,%s\n' "$file" "$digest" "$size"
    done >"$info/RECORD"
    printf '%s/RECORD,,\n' "$info" >>"$info/RECORD"
    zip -q "../dist/$name-1.0.0-py3-none-any.whl" "$name/payload.bin" "$info/"*
  )
}
pypi_smoke() {
  local suffix dir host token which targets packages
  package_repos pypi api/pypi/pypi-local
  for suffix in a b; do
    dir="$work/pypi-source-$suffix"
    wheel "aw_smoke_$suffix" "$dir"
    host=artifactweave; token=$main_token
    if [[ $suffix = b ]]; then host=upstream; token=$upstream_token; fi
    printf 'uv publish --publish-url http://%s:8081/artifactory/api/pypi/pypi-local/ --username admin --password "$AW_TOKEN" dist/*.whl\n' "$host" |
      AW_TOKEN="$token" client "$ARTIFACTWEAVE_PYTHON_IMAGE" "$dir" -i -e AW_TOKEN -e UV_INSECURE_HOST="$host"
  done
  for which in local remote virtual; do
    targets=a
    case "$which" in remote) targets=b ;; virtual) targets='a b' ;; esac
    dir=$(mktemp -d "$work/pypi-install.XXXXXXXX")
    printf 'machine artifactweave login admin password %s\n' "$main_token" >"$dir/netrc"
    packages=
    for suffix in $targets; do packages="$packages aw-smoke-$suffix==1.0.0"; done
    printf '%s\n' 'python -m venv --without-pip consumer-env' \
      "uv pip install --python consumer-env/bin/python --no-deps --no-cache --index-url http://artifactweave:8081/artifactory/api/pypi/pypi-$which/simple/ $packages" |
      client "$ARTIFACTWEAVE_PYTHON_IMAGE" "$dir" -i \
        -e UV_INSECURE_HOST=artifactweave -e UV_NO_CONFIG=true \
        -e NETRC=/work/netrc
    for suffix in $targets; do
      compare_sha "$work/pypi-source-$suffix/files/aw_smoke_$suffix/payload.bin" \
        "$dir"/consumer-env/lib/python*/site-packages/"aw_smoke_$suffix/payload.bin"
    done
  done
}
terraform_smoke() (
  export PATH="$(dirname "$ARTIFACTWEAVE_TERRAFORM_BIN"):$PATH"
  cd "$root"
  local scenario=deploy/artifactweave/terraform/identity
  TERRAFORM_WORK="$work/terraform" test/terraform/run.sh validate "$scenario" > "$work/validate.log"
  local ws
  ws=$(sed -n 's/^Terraform provider workspace: //p' "$work/validate.log")
  [[ -d $ws/scenarios/$scenario && -f $ws/terraformrc ]]
  export TF_CLI_CONFIG_FILE="$ws/terraformrc" TF_VAR_url="$base" TF_VAR_access_token="$main_token"
  cd "$ws/scenarios/$scenario"
  openssl genrsa -out "$work/identity.pem" 2048 2>/dev/null
  if ! grep -q 'BEGIN RSA PRIVATE KEY' "$work/identity.pem"; then
    openssl rsa -in "$work/identity.pem" -traditional -out "$work/identity-rsa.pem" 2>/dev/null
    mv "$work/identity-rsa.pem" "$work/identity.pem"
  fi
  TF_VAR_keypair_private_key=$(cat "$work/identity.pem")
  TF_VAR_keypair_public_key=$(openssl rsa -in "$work/identity.pem" -pubout 2>/dev/null)
  TF_VAR_user_password=$(openssl rand -hex 16)Aa1
  export TF_VAR_keypair_private_key TF_VAR_keypair_public_key TF_VAR_user_password
  export TF_VAR_repository_key=tf-team-local TF_VAR_developers_group=tf-developers TF_VAR_auditors_group=tf-auditors
  export TF_VAR_developer_user=tf-developer TF_VAR_ci_user=tf-ci TF_VAR_permission_name=tf-team TF_VAR_keypair_name=tf-signing
  terraform apply -input=false -auto-approve
  terraform plan -input=false -detailed-exitcode
  terraform destroy -input=false -auto-approve
  terraform state list >"$work/state.list"
  [[ ! -s $work/state.list ]]
)
restart() {
  docker stop --time 30 "$main" >/dev/null
  [[ $(docker inspect -f '{{.State.ExitCode}}' "$main") = 0 ]]
  docker start "$main" >/dev/null
  check 'readiness after restart' ready "$base"
  check 'token after restart' http_status 200 "$base/artifactory/api/system/version" -H "Authorization: Bearer $main_token"
  curl -fsS -H "Authorization: Bearer $main_token" "$base/artifactory/generic-local/keep/keep.bin" > "$work/restarted.bin"
  cmp "$work/generic/keep.bin" "$work/restarted.bin"
  pull_back
  npm_install npm-local a
}
signature() {
  "$ARTIFACTWEAVE_COSIGN_BIN" verify "$image" \
    --certificate-identity "https://github.com/weaveplatform/artifactweave/.github/workflows/release.yml@refs/tags/v$published" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
  docker buildx imagetools inspect "$image" --raw | jq -e '
    [.manifests[].platform | .os + "/" + .architecture] |
    index("linux/amd64") != null and index("linux/arm64") != null' >/dev/null
}
run_items() {
  local fn index=0
  for fn in identity start admin_token generic docker_roundtrip npm_smoke maven_smoke go_smoke pypi_smoke terraform_smoke restart signature; do
    index=$((index+1))
    printf -v active 'SMK-%02d' "$index"
    reason="$fn failed"
    if [[ $fn = signature && -z $published ]]; then
      report "$active N/A unsigned snapshot"
      na=1
    else
      "$fn"
      report "$active PASS"
      passed=$((passed+1))
    fi
    active=
  done
}
run_items
