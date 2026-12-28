#!/usr/bin/env bash
#
# generate-binapi.sh - Generate govpp binapi for VPP 26.10
#
# This script generates Go bindings for VPP Binary API from .api.json files.
# Generated bindings are placed in pkg/vpp/binapi/ for reproducible builds.
#
# Prerequisites:
# - VPP 26.10 installed (for .api.json files) OR .api.json files manually placed
# - govpp binapi-generator installed: go install go.fd.io/govpp/cmd/binapi-generator@v0.13.0
# - Go 1.22+
#
# Usage:
#   ./scripts/generate-binapi.sh [options]
#
# Options:
#   --api-dir PATH    Path to VPP .api.json files (default: /usr/share/vpp/api)
#   --output-dir PATH Output directory for generated binapi (default: pkg/vpp/binapi)
#   --minimal         Generate only minimal binapi for PoC (vpe only)
#   --help            Show this help message

set -e
set -o pipefail

# Default configuration
API_DIR="${VPP_API_DIR:-/usr/share/vpp/api}"
OUTPUT_DIR="pkg/vpp/binapi"
MINIMAL_MODE=false

# Colors
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

# Parse arguments
while [[ $# -gt 0 ]]; do
    case $1 in
        --api-dir)
            API_DIR="$2"
            shift 2
            ;;
        --output-dir)
            OUTPUT_DIR="$2"
            shift 2
            ;;
        --minimal)
            MINIMAL_MODE=true
            shift
            ;;
        --help)
            sed -n '2,/^$/p' "$0" | sed 's/^# \?//'
            exit 0
            ;;
        *)
            echo -e "${RED}Error: Unknown option: $1${NC}" >&2
            echo "Run with --help for usage information" >&2
            exit 1
            ;;
    esac
done

echo "=================================================="
echo "  govpp binapi Generator for VPP 26.10"
echo "=================================================="
echo ""

# Check if binapi-generator is installed
if ! command -v binapi-generator &> /dev/null; then
    echo -e "${YELLOW}Warning: binapi-generator not found${NC}"
    echo "Installing binapi-generator v0.13.0..."
    go install go.fd.io/govpp/cmd/binapi-generator@v0.13.0
    echo -e "${GREEN}binapi-generator installed${NC}"
    echo ""
fi

# Verify binapi-generator version
BINAPI_VERSION=$(binapi-generator --version 2>&1 | grep -oP 'v\d+\.\d+\.\d+' || echo "unknown")
echo "binapi-generator version: $BINAPI_VERSION"
echo ""

# Check if API directory exists
if [[ ! -d "$API_DIR" ]]; then
    echo -e "${RED}Error: API directory not found: $API_DIR${NC}" >&2
    echo ""
    echo "Possible solutions:"
    echo "1. Install VPP 26.10 (see docs/getting-started/vpp-setup-debian.md)"
    echo "2. Specify custom path: --api-dir /path/to/api"
    exit 1
fi

echo "API directory: $API_DIR"
echo "Output directory: $OUTPUT_DIR"
echo "Minimal mode: $MINIMAL_MODE"
echo ""

# Create output directory
mkdir -p "$OUTPUT_DIR"

# APIs used by arca-router. The generator resolves the API files under
# $API_DIR (core/ and plugins/) and also generates the type modules they import.
if [[ "$MINIMAL_MODE" == "true" ]]; then
    echo "Generating minimal binapi (PoC mode)..."
    APIS=(vpe)
else
    APIS=(vpe memclnt interface ip mpls sr sr_mpls l2 af_packet dev rdma tapv2 lcp vrrp vxlan bond lacp acl ipfix_export flowprobe policer classify nat44_ed nat64)
fi

echo ""
echo "Generating binapi: ${APIS[*]}"
echo ""

binapi-generator \
    --input="$API_DIR" \
    --output-dir="$OUTPUT_DIR" \
    --gen=rpc \
    --import-prefix="github.com/akam1o/arca-router/pkg/vpp/binapi" \
    "${APIS[@]}"

echo ""
echo -e "${GREEN}binapi generation complete!${NC}"
echo ""
echo "Generated files:"
ls -lh "$OUTPUT_DIR"
echo ""

# Verify generated files
echo "Verifying generated files..."
if go build ./... > /dev/null 2>&1; then
    echo -e "${GREEN}✓${NC} Build verification passed"
else
    echo -e "${YELLOW}Warning: Build verification failed${NC}"
    echo "This may be expected if VPP types are not yet integrated"
fi

echo ""
echo "Next steps:"
echo "1. Review generated binapi in $OUTPUT_DIR"
echo "2. Commit generated files to repository"
if [[ "$MINIMAL_MODE" == "true" ]]; then
    echo "3. Review minimal generated bindings and run relevant VPP client tests"
    echo "4. Generate full binapi: ./scripts/generate-binapi.sh (without --minimal)"
else
    echo "3. Implement VPP client: pkg/vpp/govpp_client.go"
    echo "4. Run integration tests"
fi
echo ""
echo "For more information, see docs/development/govpp-compatibility.md"
