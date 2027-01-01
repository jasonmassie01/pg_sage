#!/usr/bin/env node
// A zero exit still needs every selected package and a complete test stream.
import { readFileSync } from 'node:fs';
import { parseStream, triage } from './go-test-retry.mjs';

try {
  const [report, packages] = process.argv.slice(2);
  const inventory = readFileSync(packages, 'utf8');
  const stream = parseStream(readFileSync(report));
  const { blocked } = triage(stream, { inventory, success: true });
  if (blocked.length) throw new Error(blocked.join('\n'));
  console.log('Verified complete go test results for %d packages', stream.packages.size);
} catch (error) {
  console.error('go-test-stream: %s', error.message);
  process.exitCode = 1;
}
