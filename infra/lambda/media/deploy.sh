#!/usr/bin/env bash
# Build and upload the lovecabinet-media Lambda (Node.js 22, arm64). Needs npm, zip and AWS credentials.
#   ./deploy.sh            update the function's code
# One-time setup (bucket CORS/acceleration/lifecycle, roles, function, S3 trigger) is listed in README.md.
set -euo pipefail
cd "$(dirname "$0")"
FUNCTION=${FUNCTION:-lovecabinet-media}
REGION=${REGION:-ap-southeast-2}
rm -rf node_modules build.zip
npm install --os=linux --cpu=arm64 --libc=glibc --omit=dev --no-audit --no-fund  # sharp's prebuilt arm64 libvips
zip -qr build.zip index.mjs package.json node_modules
aws lambda update-function-code --region "$REGION" --function-name "$FUNCTION" --zip-file fileb://build.zip --query LastModified --output text
aws lambda wait function-updated --region "$REGION" --function-name "$FUNCTION"
rm build.zip
echo "Deployed $FUNCTION"
