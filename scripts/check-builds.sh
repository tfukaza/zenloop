#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
build_dir=$(mktemp -d)
trap 'rm -rf "$build_dir"' EXIT HUP INT TERM

check_dependencies() (
    target=$1
    tags=$2
    selected=$3
    deps=$(go list -deps -tags "$tags" "$target")
    for prefix in github.com/openai/openai-go/ github.com/anthropics/anthropic-sdk-go/ google.golang.org/genai; do
        case "$deps" in *"$prefix"*) echo "Unexpected vendor SDK: $target ($tags)" >&2; exit 1 ;; esac
    done
    for vendor in openai anthropic google inception; do
        present=false
        case "$deps" in *"github.com/tfukaza/zenloop/sdk/provider/$vendor"*) present=true ;; esac
        case ",$selected," in
            *",$vendor,"*)
                if [ "$present" != true ]; then echo "Missing $vendor adapter: $target ($tags)" >&2; exit 1; fi ;;
            *)
                if [ "$present" = true ]; then echo "Unexpected $vendor adapter: $target ($tags)" >&2; exit 1; fi ;;
        esac
    done
)

check_sandbox_adapter() (
    target=$1
    tags=$2
    expected=$3
    deps=$(go list -deps -tags "$tags" "$target")
    present=false
    case "$deps" in
        *github.com/tfukaza/zenloop/sdk/tool/sandbox/docker*) present=true ;;
    esac
    if [ "$present" != "$expected" ]; then
        echo "Sandbox adapter dependency mismatch: $target ($tags), Docker=$present, expected=$expected" >&2
        exit 1
    fi
)

for target in ./sdk ./code ./sdk/tool/sandbox ./sdk/tool/sandbox/internal/runnercmd; do
    check_sandbox_adapter "$target" '' false
done

check_dependencies ./sdk '' ''
check_dependencies ./code '' 'openai,anthropic,google,inception'
sdk_deps=$(go list -deps ./sdk/...)
case "$sdk_deps" in
    *github.com/valkey-io/valkey-go*|*github.com/tfukaza/zenloop/garden*)
        echo 'SDK unexpectedly depends on the Zenloop Garden service or Valkey client.' >&2
        exit 1 ;;
esac
case "$sdk_deps" in
    *github.com/tfukaza/zenloop/code*|*go.yaml.in/yaml/v3*)
        echo 'SDK unexpectedly depends on coding-harness/YAML configuration.' >&2
        exit 1 ;;
esac
for tags in '' zenloop_openai zenloop_anthropic zenloop_google zenloop_inception \
    zenloop_openai,zenloop_anthropic zenloop_openai,zenloop_google zenloop_openai,zenloop_inception \
    zenloop_anthropic,zenloop_google zenloop_anthropic,zenloop_inception zenloop_google,zenloop_inception \
    zenloop_openai,zenloop_anthropic,zenloop_google zenloop_openai,zenloop_anthropic,zenloop_inception \
    zenloop_openai,zenloop_google,zenloop_inception zenloop_anthropic,zenloop_google,zenloop_inception \
    zenloop_openai,zenloop_anthropic,zenloop_google,zenloop_inception zenloop_all; do
    selected=$(printf '%s' "$tags" | sed 's/zenloop_//g')
    if [ -z "$tags" ] || [ "$tags" = zenloop_all ]; then selected=openai,anthropic,google,inception; fi
    check_dependencies ./code/cli "$tags" "$selected"
    check_sandbox_adapter ./code/cli "$tags" false
    go build -tags "$tags" -o "$build_dir/zlc" ./code/cli
    actual=$("$build_dir/zlc" providers)
    expected=$(printf '%s' "$selected" | tr ',' '\n' | sort)
    if [ "$actual" != "$expected" ]; then
        echo "Provider registry mismatch ($tags): $actual" >&2
        exit 1
    fi
done
# Adapter tags are independent of provider tags and never activate isolation.
for provider_tags in '' zenloop_openai zenloop_all; do
    tags=zenloop_sandbox_docker
    selected=openai,anthropic,google,inception
    if [ -n "$provider_tags" ]; then tags="$provider_tags,$tags"; fi
    if [ "$provider_tags" = zenloop_openai ]; then selected=openai; fi
    check_dependencies ./code/cli "$tags" "$selected"
    check_sandbox_adapter ./code/cli "$tags" true
    go build -tags "$tags" -o "$build_dir/zlc" ./code/cli
    actual=$("$build_dir/zlc" providers)
    expected=$(printf '%s' "$selected" | tr ',' '\n' | sort)
    if [ "$actual" != "$expected" ]; then
        echo "Provider registry mismatch with Docker adapter ($tags): $actual" >&2
        exit 1
    fi
    go test -tags "$tags" ./code/cli -run '^(TestCLISandbox.*|TestCLIExplicitDockerAdapter|TestCLIDockerHelpAndMissingImage)$' -count=1
done

for vendor in openai anthropic google inception; do
    check_dependencies "./examples/$vendor" '' "$vendor"
    go build -o "$build_dir/example-$vendor" "./examples/$vendor"
done
# Verify environment/proxy builds and native-store unavailability without CGO.
CGO_ENABLED=0 go build -o "$build_dir/zlc-no-cgo" ./code/cli
CGO_ENABLED=0 go test ./sdk/credential ./internal/integration -run 'Test(UnavailableNativeKeychain|ProviderDefaultEnvironment|DynamicCredentialsAtHTTPBoundary)' -count=1
GOOS=linux CGO_ENABLED=0 go test -c -o "$build_dir/credential-linux.test" ./sdk/credential
echo 'Provider and sandbox adapter isolation and all build combinations passed.'
