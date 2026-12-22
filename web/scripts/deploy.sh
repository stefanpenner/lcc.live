#!/usr/bin/env bash
set -euo pipefail

# Deploy lcc.live to Fly.io or local Docker using Bazel-built OCI images

# --- begin runfiles.bash initialization v3 ---
# Copy-pasted from the Bazel Bash runfiles library v3.
set -uo pipefail
set +e
f=bazel_tools/tools/bash/runfiles/runfiles.bash
source "${RUNFILES_DIR:-/dev/null}/$f" 2>/dev/null ||
  source "$(grep -sm1 "^$f " "${RUNFILES_MANIFEST_FILE:-/dev/null}" | cut -f2- -d' ')" 2>/dev/null ||
  source "$0.runfiles/$f" 2>/dev/null ||
  source "$(grep -sm1 "^$f " "$0.runfiles_manifest" | cut -f2- -d' ')" 2>/dev/null ||
  source "$(grep -sm1 "^$f " "$0.exe.runfiles_manifest" | cut -d' ' -f2- -d' ')" 2>/dev/null ||
  {
    echo >&2 "ERROR: cannot find $f"
    exit 1
  }
f=
set -e
# --- end runfiles.bash initialization v3 ---

# Configuration
IMAGE_NAME="lcc.live:latest"
CONTAINER_NAME="lcc-live"
MAX_IMAGE_LOAD_WAIT=120  # Maximum seconds to wait for image loading
MAX_CONTAINER_START_WAIT=30  # Maximum seconds to wait for container to be ready
HEALTH_CHECK_RETRIES=10  # Number of health check retries
FLY_LIVENESS_RETRIES=20  # Post-deploy liveness polls, 3s apart
FLY_LIVENESS_URL="https://lcc.live/healthcheck"
FLY_READY_URL="https://lcc.live/_/ready"

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Logging functions
log_info() {
    echo -e "${BLUE}ℹ${NC} $1"
}

log_success() {
    echo -e "${GREEN}✅${NC} $1"
}

log_warning() {
    echo -e "${YELLOW}⚠${NC} $1"
}

log_error() {
    echo -e "${RED}❌${NC} $1"
}

# Check if Docker is available and running
check_docker() {
    if ! command -v docker &> /dev/null; then
        log_error "Docker is not installed or not in PATH"
        exit 1
    fi
    
    if ! docker info &> /dev/null; then
        log_error "Docker daemon is not running. Please start Docker Desktop."
        exit 1
    fi
    
    log_success "Docker is available and running"
}

# Detect platform and show warning if needed
detect_platform() {
    local platform=$(uname -m)
    local docker_platform=$(docker version --format '{{.Server.Arch}}' 2>/dev/null || echo "unknown")
    
    if [[ "$platform" == "arm64" && "$docker_platform" == "x86_64" ]]; then
        log_warning "Running on Apple Silicon (ARM64) with x86_64 Docker - emulation may be slower"
        log_info "Consider building ARM64 images for better performance"
    fi
}

# Comprehensive cleanup of existing containers and images
cleanup_existing() {
    log_info "Cleaning up existing containers and images..."
    
    # Stop and remove named container
    if docker ps -a --format '{{.Names}}' | grep -q "^${CONTAINER_NAME}$"; then
        log_info "Stopping existing '${CONTAINER_NAME}' container..."
        docker stop "${CONTAINER_NAME}" 2>/dev/null || true
        docker rm "${CONTAINER_NAME}" 2>/dev/null || true
        log_success "Removed existing '${CONTAINER_NAME}' container"
    fi
    
    # Remove any containers using our image
    local existing_containers=$(docker ps -a -q --filter ancestor="${IMAGE_NAME}" 2>/dev/null || true)
    if [ -n "$existing_containers" ]; then
        log_info "Removing containers using ${IMAGE_NAME}..."
        echo "$existing_containers" | xargs docker stop 2>/dev/null || true
        echo "$existing_containers" | xargs docker rm 2>/dev/null || true
        log_success "Removed old containers"
    fi
    
    # Clean up dangling images (optional - be careful with this)
    local dangling_images=$(docker images -f "dangling=true" -q 2>/dev/null || true)
    if [ -n "$dangling_images" ]; then
        log_info "Cleaning up dangling images..."
        echo "$dangling_images" | xargs docker rmi 2>/dev/null || true
    fi
}

# Load image with timeout and better error handling
load_image() {
    log_info "Loading image into Docker..."
    
    # Always remove old image to ensure we get the latest from Bazel
    # This prevents stale images when Bazel cache says "up-to-date" but Docker has old content
    if docker image inspect "${IMAGE_NAME}" &> /dev/null; then
        log_info "Removing existing image ${IMAGE_NAME} to ensure fresh load..."
        docker rmi "${IMAGE_NAME}" 2>/dev/null || true
    fi
    
    # Load image with timeout
    log_info "Loading image (this may take a moment)..."
    if timeout "${MAX_IMAGE_LOAD_WAIT}" "$IMAGE_LOAD" 2>&1 | tee /tmp/image_load.log; then
        log_success "Image loaded successfully"
    else
        local exit_code=$?
        if [ $exit_code -eq 124 ]; then
            log_warning "Image loading timed out after ${MAX_IMAGE_LOAD_WAIT}s"
            log_info "This is a known issue with oci_load on some systems"
            log_info "Checking if image already exists and is usable..."
            
            # Check if we can use the existing image
            if docker image inspect "${IMAGE_NAME}" &> /dev/null; then
                log_success "Using existing image ${IMAGE_NAME}"
                return 0
            else
                log_error "No usable image found. Try these solutions:"
                log_info "1. Run: docker system prune -f && ./b deploy:local"
                log_info "2. Restart Docker Desktop"
                log_info "3. Use: ./b deploy:clean (includes cleanup)"
                exit 1
            fi
        else
            log_error "Image loading failed with exit code $exit_code"
            log_info "Image load output:"
            cat /tmp/image_load.log 2>/dev/null || true
            exit 1
        fi
    fi
    
    # Verify image was loaded
    if ! docker image inspect "${IMAGE_NAME}" &> /dev/null; then
        log_error "Image ${IMAGE_NAME} not found after loading"
        exit 1
    fi
}

# Report the deep check. Never fails the deploy — see wait_for_health.
wait_for_ready() {
    local port="$1"
    local retries=0

    while [ $retries -lt $HEALTH_CHECK_RETRIES ]; do
        if curl -s -f "http://localhost:${port}/_/ready" >/dev/null 2>&1; then
            log_success "Container is ready (images live, pages render)"
            return 0
        fi
        retries=$((retries + 1))
        sleep 2
    done

    log_warning "Container is alive but not ready: $(curl -s "http://localhost:${port}/_/ready")"
    log_warning "The site serves pages. The camera origins are not answering."
    return 0
}

# Wait for the deployed machine to answer liveness.
#
# /healthcheck is liveness only, so this waits for the new process to serve and
# nothing more. Camera origins are not part of the answer.
wait_for_fly_liveness() {
    local retries=0

    log_info "Waiting for the deployed machine to answer /healthcheck..."
    while [ $retries -lt $FLY_LIVENESS_RETRIES ]; do
        if curl -s -f -o /dev/null "${FLY_LIVENESS_URL}"; then
            log_success "Deployed machine is live"
            report_fly_ready
            return 0
        fi
        retries=$((retries + 1))
        sleep 3
    done

    log_warning "No liveness answer from ${FLY_LIVENESS_URL} after $((FLY_LIVENESS_RETRIES * 3))s"
    log_warning "Check: fly status --config ${FLY_TOML_DIR}/fly.toml"
    return 0
}

# Report the deep check against production. Never fails the deploy.
report_fly_ready() {
    local body
    body="$(curl -s "${FLY_READY_URL}" || true)"
    if curl -s -f -o /dev/null "${FLY_READY_URL}"; then
        log_success "Deployed machine is ready: ${body}"
    else
        log_warning "Deployed machine is live but not ready: ${body}"
        log_warning "The site serves pages. The camera origins are not answering."
    fi
}

# Wait for container to be healthy
#
# Two probes, because they answer different questions:
#   /healthcheck is liveness. It must pass, or the container is broken.
#   /_/ready is the deep check (first fetch cycle done, images live, all six
#   pages render). It is a warning here: unreachable camera origins are an
#   alert for a human, never a reason to fail a deploy.
wait_for_health() {
    local container_id="$1"
    local port="$2"
    local retries=0
    
    log_info "Waiting for container to be healthy..."
    
    while [ $retries -lt $HEALTH_CHECK_RETRIES ]; do
        if curl -s -f "http://localhost:${port}/healthcheck" >/dev/null 2>&1; then
            log_success "Container is healthy"
            wait_for_ready "${port}"
            return 0
        fi
        
        retries=$((retries + 1))
        log_info "Health check attempt ${retries}/${HEALTH_CHECK_RETRIES}..."
        sleep 2
    done
    
    log_error "Container failed health checks after ${HEALTH_CHECK_RETRIES} attempts"
    log_info "Container logs:"
    docker logs "${container_id}" 2>&1 | tail -20
    return 1
}

# First two arguments are the image_load and image_push executables from Bazel
IMAGE_LOAD="${1:?Missing image_load location}"
IMAGE_PUSH="${2:?Missing image_push location}"
# Third argument is the deployment target (fly or local)
TARGET="${3:-fly}"

if [ "$TARGET" = "local" ]; then
  # Pre-deployment checks and cleanup for local Docker
  check_docker
  detect_platform
  cleanup_existing
  load_image

  log_success "Image loaded into Docker!"

  # Run the new container with dynamic port allocation and API secrets
  log_info "Starting container with dynamic port allocation..."

  # Build environment variable arguments for API tokens
  ENV_ARGS=""
  ENV_VARS_PASSED=""

  if [ -n "${UDOT_API_KEY:-}" ]; then
    ENV_ARGS="$ENV_ARGS -e UDOT_API_KEY=$UDOT_API_KEY"
    ENV_VARS_PASSED="$ENV_VARS_PASSED UDOT_API_KEY"
  fi
  if [ -n "${CLOUDFLARE_ZONE_ID:-}" ]; then
    ENV_ARGS="$ENV_ARGS -e CLOUDFLARE_ZONE_ID=$CLOUDFLARE_ZONE_ID"
    ENV_VARS_PASSED="$ENV_VARS_PASSED CLOUDFLARE_ZONE_ID"
  fi
  if [ -n "${CLOUDFLARE_API_TOKEN:-}" ]; then
    ENV_ARGS="$ENV_ARGS -e CLOUDFLARE_API_TOKEN=$CLOUDFLARE_API_TOKEN"
    ENV_VARS_PASSED="$ENV_VARS_PASSED CLOUDFLARE_API_TOKEN"
  fi
  if [ -n "${SENTRY_DSN:-}" ]; then
    ENV_ARGS="$ENV_ARGS -e SENTRY_DSN=$SENTRY_DSN"
    ENV_VARS_PASSED="$ENV_VARS_PASSED SENTRY_DSN"
  fi

  if [ -n "$ENV_VARS_PASSED" ]; then
    log_info "Passing API tokens from environment:$ENV_VARS_PASSED"
  fi

  CONTAINER_ID=$(docker run -d -p 0:3000 $ENV_ARGS --name "${CONTAINER_NAME}" "${IMAGE_NAME}")
  log_success "Container started: ${CONTAINER_ID:0:12}"

  # Wait for container to be ready
  sleep 2

  # Check if it's running and get the assigned port
  if docker ps | grep -q "${CONTAINER_NAME}"; then
    # Get the dynamically assigned port
    HOST_PORT=$(docker port "${CONTAINER_NAME}" 3000 | cut -d: -f2)
    
    # Wait for health check
    if wait_for_health "${CONTAINER_ID}" "${HOST_PORT}"; then
      echo ""
      log_success "Deployment complete!"
      echo "🌐 Server running on: http://localhost:${HOST_PORT}"
      echo "🔍 Liveness: http://localhost:${HOST_PORT}/healthcheck"
      echo "🔍 Readiness: http://localhost:${HOST_PORT}/_/ready"
      echo "🔍 Version: http://localhost:${HOST_PORT}/_/version"
      echo ""
      echo "📊 View logs: docker logs -f ${CONTAINER_NAME}"
      echo "🛑 Stop: docker stop ${CONTAINER_NAME}"
    else
      log_error "Container failed health checks"
      exit 1
    fi
  else
    log_error "Container failed to start. Check logs:"
    docker logs "${CONTAINER_NAME}"
    exit 1
  fi
else
  log_info "Deploying to Fly.io (Docker-free via oci_push)..."
  # fly.toml lives in web/ — find it relative to the workspace
  FLY_TOML_DIR="$(cd "$(dirname "$0")" && pwd)"
  # Walk up to find web/fly.toml
  for candidate in "${FLY_TOML_DIR}/../../web" "${BUILD_WORKSPACE_DIRECTORY:-}/web" "web" "$(git rev-parse --show-toplevel 2>/dev/null)/web"; do
    if [ -f "${candidate}/fly.toml" ]; then
      FLY_TOML_DIR="$(cd "${candidate}" && pwd)"
      break
    fi
  done

  FLY_TAG="$(git -C "${BUILD_WORKSPACE_DIRECTORY:-$FLY_TOML_DIR}" rev-parse --short HEAD 2>/dev/null || date +%Y%m%d%H%M%S)"
  FLY_IMAGE="registry.fly.io/lcc-live-dark-paper-70:${FLY_TAG}"

  log_info "Authenticating Fly registry credentials..."
  fly auth docker

  log_info "Pushing OCI image ${FLY_IMAGE}..."
  "$IMAGE_PUSH" --tag "${FLY_TAG}"

  fly deploy --image "${FLY_IMAGE}" --config "${FLY_TOML_DIR}/fly.toml"

  if [ $? -eq 0 ]; then
    log_success "Deployment complete!"
    echo "🔍 Check version at: https://lcc.live/_/version"

    # strategy = "immediate" restarts the single machine, so fly reports a good
    # state before the new process listens. An immediate `fly ssh console` then
    # fails with "has no started VMs" and set -e kills the deploy after it
    # already succeeded. Wait for liveness first.
    wait_for_fly_liveness

    # A cache purge is a nicety, not the deploy. Never fail on it.
    log_info "Purging Cloudflare cache..."
    if fly ssh console --config "${FLY_TOML_DIR}/fly.toml" -C "/usr/local/bin/lcc-live purge-cache"; then
      log_success "Deployment and cache purge complete!"
    else
      log_warning "Cache purge failed. The deploy is live. Retry with:"
      echo "    fly ssh console --config ${FLY_TOML_DIR}/fly.toml -C '/usr/local/bin/lcc-live purge-cache'"
    fi
  else
    log_error "Deployment failed"
    exit 1
  fi
fi