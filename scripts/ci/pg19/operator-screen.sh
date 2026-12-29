#!/usr/bin/env bash
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-refresh-c1 ]]
cd sidecar/web
node --version
npm --version
pages=(src/pages/{UpgradePage.jsx,UpgradeSettings.jsx,UpgradeSettingsCheck.js})
publication=src/pages/UpgradePublication.test.jsx
sha256sum package-lock.json "${pages[@]}" "$publication" \
    src/pages/UpgradeReceipt.test.jsx \
  src/pages/{DatabaseChecks,UpgradeMethods,UpgradeChoiceRefresh,UpgradeSettingsReview}.test.jsx
npm ci --no-audit --no-fund
lint=0
tests=0
./node_modules/.bin/eslint "${pages[@]}" "$publication" \
    src/pages/UpgradeReceipt.test.jsx \
  src/pages/{UpgradeMethods,UpgradeChoiceRefresh,UpgradeSettingsReview}.test.jsx || lint=$?
result="$RUNNER_TEMP/operator-screen.json"
[[ ! -e "$result" ]]
npm run test -- --maxWorkers=2 --reporter=json --outputFile="$result" \
  src/pages/{DatabaseChecks,UpgradeMethods,UpgradeChoiceRefresh,UpgradeSettingsReview}.test.jsx \
  "$publication" \
    src/pages/UpgradeReceipt.test.jsx || tests=$?
echo "CHECK screen lint=$lint tests=$tests"
node ../../scripts/ci/pg19/operator-report.mjs "$result"
(( tests == 0 && lint == 0 ))

# Exercise the route selected by the checked-in entry and compare it with a fresh build.
bundle=../../scripts/ci/pg19/upgrade_bundle.mjs
sha256sum "$bundle"
NODE_ENV=production node --experimental-vm-modules "$bundle" tracked
npm run build
NODE_ENV=production node --experimental-vm-modules "$bundle" rebuilt
