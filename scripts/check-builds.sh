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
    for prefix in github.com/openai/openai-go/ github.com/anthropics/anthropic-sdk-go/ google.golang.org/genai github.com/OpenRouterTeam/go-sdk; do
        case "$deps" in *"$prefix"*) echo "Unexpected vendor SDK: $target ($tags)" >&2; exit 1 ;; esac
    done
    for vendor in openai anthropic google inception openrouter typesafe; do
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

check_mcp_dependencies() (
 target=$1
 tags=$2
 expected=$3
 deps=$(go list -deps -tags "$tags" "$target")
 present=false
 case "$deps" in *github.com/modelcontextprotocol/go-sdk/mcp*) present=true ;; esac
 if [ "$present" != "$expected" ]; then
  echo "MCP dependency mismatch: $target ($tags), present=$present expected=$expected" >&2
  exit 1
 fi
)

check_dependency_isolation() {
    for target in ./sdk ./code ./sdk/tool/sandbox ./sdk/tool/sandbox/cmd/zenloop-sandbox; do
        check_sandbox_adapter "$target" '' false
    done

    check_dependencies ./sdk '' ''
    check_dependencies ./code '' 'openai,anthropic,google,inception,openrouter'
    sdk_deps=$(go list -deps ./sdk/...)
    case "$sdk_deps" in
        *github.com/tfukaza/zenloop/code*)
            echo 'SDK unexpectedly depends on the coding harness.' >&2
            exit 1 ;;
    esac

    # code/recipe and sdk/capability must not depend on a YAML library at all.
    # sdk/workflow reaches one through the root package and sdk/skill, so only
    # its direct imports are checked.
    schema_deps=$(go list -deps ./code/recipe ./sdk/capability)
    workflow_imports=$(go list -f '{{join .Imports " "}}' ./sdk/workflow)
    case "$schema_deps $workflow_imports" in
        *yaml*)
            echo 'Definition schema packages unexpectedly depend on a YAML library.' >&2
            exit 1 ;;
    esac

    cli_deps=$(go list -deps ./code/cmd/zlc)
    sdk_modules=$(GOWORK=off go -C sdk list -m all)
    for deps in "$sdk_deps" "$cli_deps" "$sdk_modules"; do
        case "$deps" in
            *github.com/valkey-io/valkey-go*|*turso.tech/*|*github.com/tursodatabase/*)
                echo 'Valkey or Turso leaked into the SDK, standard CLI, or SDK module.' >&2
                exit 1 ;;
        esac
    done

    check_mcp_dependencies ./sdk '' false
    mcp_deps=$(go list -deps ./sdk/mcp)
    if printf '%s\n' "$mcp_deps" | grep -Fxq 'github.com/tfukaza/zenloop/sdk'; then
        echo 'MCP transport unexpectedly depends on the SDK runtime.' >&2
        exit 1
    fi
    check_mcp_dependencies ./code '' false
    check_mcp_dependencies ./code/cmd/zlc '' false
    check_mcp_dependencies ./code/cmd/zlc zenloop_mcp true
    check_mcp_dependencies ./code/cmd/zlc zenloop_all true
    check_mcp_dependencies ./code/toolcontainer/cmd/worker '' true
}

check_provider_builds() {
    provider_combinations=''
    for vendor in openai anthropic google inception openrouter; do
        additions="zenloop_$vendor"
        for combination in $provider_combinations; do
            additions="$additions $combination,zenloop_$vendor"
        done
        provider_combinations="$provider_combinations $additions"
    done
    for tags in '' $provider_combinations zenloop_all; do
        selected=$(printf '%s' "$tags" | sed 's/zenloop_//g')
        if [ -z "$tags" ] || [ "$tags" = zenloop_all ]; then selected=openai,anthropic,google,inception,openrouter; fi
        check_dependencies ./code/cmd/zlc "$tags" "$selected"
        check_sandbox_adapter ./code/cmd/zlc "$tags" false
        go build -tags "$tags" -o "$build_dir/zlc" ./code/cmd/zlc
        actual=$("$build_dir/zlc" providers)
        expected=$(printf '%s' "$selected" | tr ',' '\n' | sort)
        if [ "$actual" != "$expected" ]; then
            echo "Provider registry mismatch ($tags): $actual" >&2
            exit 1
        fi
    done
}

check_adapter_builds() {
    for tags in zenloop_mcp zenloop_mcp,zenloop_openai; do
        go build -tags "$tags" -o "$build_dir/zlc-mcp" ./code/cmd/zlc
        go test -tags "$tags" ./code/cmd/zlc -run '^TestMCP' -count=1
    done
    # Adapter tags are independent of provider tags and never activate isolation.
    for provider_tags in '' zenloop_openai zenloop_all; do
        tags=zenloop_sandbox_docker
        selected=openai,anthropic,google,inception,openrouter
        if [ -n "$provider_tags" ]; then tags="$provider_tags,$tags"; fi
        if [ "$provider_tags" = zenloop_openai ]; then selected=openai; fi
        check_dependencies ./code/cmd/zlc "$tags" "$selected"
        check_sandbox_adapter ./code/cmd/zlc "$tags" true
        go build -tags "$tags" -o "$build_dir/zlc" ./code/cmd/zlc
        actual=$("$build_dir/zlc" providers)
        expected=$(printf '%s' "$selected" | tr ',' '\n' | sort)
        if [ "$actual" != "$expected" ]; then
            echo "Provider registry mismatch with Docker adapter ($tags): $actual" >&2
            exit 1
        fi
        go test -tags "$tags" ./code/cmd/zlc -run '^(TestCLISandbox.*|TestCLIExplicitDockerAdapter|TestCLIDockerHelpAndMissingImage)$' -count=1
    done
}

check_example_builds() {
    for vendor in openai anthropic google inception openrouter; do
        check_dependencies "./sdk/examples/providers/$vendor" '' "$vendor"
        go build -o "$build_dir/example-$vendor" "./sdk/examples/providers/$vendor"
    done
    for vendor in openai typesafe; do
        check_dependencies "./sdk/examples/decisions/$vendor" '' "$vendor"
        go build -o "$build_dir/decision-$vendor" "./sdk/examples/decisions/$vendor"
    done
    # Verify environment/proxy builds and native-store unavailability without CGO.
    CGO_ENABLED=0 go build -o "$build_dir/zlc-no-cgo" ./code/cmd/zlc
    CGO_ENABLED=0 go test ./sdk/credential ./code/internal/integration -run 'Test(UnavailableNativeKeychain|ProviderDefaultEnvironment|DynamicCredentialsAtHTTPBoundary)' -count=1
    GOOS=linux CGO_ENABLED=0 go test -c -o "$build_dir/credential-linux.test" ./sdk/credential
    direct_tool_deps=$(go list -deps ./sdk/tool/files ./sdk/tool/shell ./sdk/tool/background)
    case "$direct_tool_deps" in
        *google.golang.org/grpc*|*github.com/tfukaza/zenloop/sdk/toolworker*)
            echo 'Direct tools unexpectedly depend on remote worker transport.' >&2
            exit 1 ;;
    esac
    check_dependencies ./sdk/examples/toolworker/cmd/worker '' ''
    CGO_ENABLED=0 GOOS=linux go build -o "$build_dir/tool-worker" ./sdk/examples/toolworker/cmd/worker
    CGO_ENABLED=0 GOOS=linux go build -o "$build_dir/worker-example-agent" ./sdk/examples/toolworker/cmd/agent
}

usage() {
    echo "Usage: $0 [dependencies|providers|adapters|examples]" >&2
    exit 2
}

case "$#" in
    0) set -- dependencies providers adapters examples ;;
    1) ;;
    *) usage ;;
esac

for group in "$@"; do
    case "$group" in
        dependencies) check_dependency_isolation ;;
        providers) check_provider_builds ;;
        adapters) check_adapter_builds ;;
        examples) check_example_builds ;;
        *) usage ;;
    esac
    echo "Build checks passed: $group"
done
