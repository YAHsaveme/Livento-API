const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const { test } = require('node:test');
const { validate } = require('./validate-aws-canary-evidence.cjs');

const rows = [
  'livento-staging-canary-v1',
  'choice bootstrap docker-proxy',
  'choice preview disabled-approved',
  'choice monitors not-configured',
  'connector us-test-1a verified',
  'connector us-test-1b verified',
];
for (const check of `ecs-registration ssm-secrets-bootstrap logs dns-cold-start
  inventory-reconciled registry-cold-pull registry-auth-and-layers direct-https-denied proxy-https-denied
  direct-tcp-dns-denied direct-udp-dns-denied feature-parity egress-rollback
  livekit-signaling livekit-media facebook-preview connector-failover connector-restored
  internal-origin internet-origin-denied origin-tls origin-header-overwrite
  missing-origin-header-denied wrong-origin-header-denied default-404
  target-health tunnel-health routed-api api-route-parity signed-webhooks
  websocket-upgrade origin-rollback`.trim().split(/\s+/)) rows.push(`check ${check} verified`);
for (const entry of [
  'ecs-host/lifecycle ecs.example.test https 443',
  'ecs-host/operations ops.example.test https 443',
  'ecs-host/registry registry.example.test https 443',
  'stream-service/livekit-signaling rtc.example.test wss 443',
  'ai-publisher-agent/livekit-signaling rtc.example.test wss 443',
  'ai-publisher-agent/livekit-media rtc.example.test udp 7882',
  'cloudflared/tunnel tunnel.example.test udp 7844',
]) {
  const [feature, ...endpoint] = entry.split(' ');
  rows.push(`coverage ${feature} enabled`, `destination ${feature} verified ${endpoint.join(' ')}`);
}
for (const feature of `ecs-host/telemetry ecs-host/sts-kms ecs-host/patching
  stream-service/storage stream-service/livekit-recording-layout
  ai-connector-service/ai-runtime ai-connector-service/avatar customer-service/payments
  customer-service/notifications auth-service/google platform-connector-service/facebook
  platform-connector-service/facebook-preview platform-connector-service/tiktok
  platform-connector-service/youtube platform-connector-service/twitch
  platform-admin-service/external-providers private-services/backend`.trim().split(/\s+/)) {
  rows.push(`coverage ${feature} disabled`);
}
const fixture = rows.map(row => row.replaceAll(' ', '\t')).join('\n') + '\n';

test('accepts both preview and registry choices with corresponding attestations', () => {
  assert.deepEqual(validate(fixture.replaceAll('\n', '\r\n')), []);
  const proxy = fixture.replace('disabled-approved', 'dedicated-proxy')
    .replace('facebook-preview\tdisabled', 'facebook-preview\tenabled');
  assert.deepEqual(validate(proxy.replace('docker-proxy', 'private-ecr-mirror')
    + 'destination\tplatform-connector-service/facebook-preview\tverified\tcdn.example.test\thttps\t443\n'), []);
});

test('blocks missing and unavailable coverage, checks, and placement', () => {
  const incomplete = fixture.replace('logs\tverified', 'logs\tunavailable')
    .replace(/^destination\tecs-host\/registry.*\n/m, '')
    .replace(/^coverage\tcustomer-service\/payments.*\n/m, '')
    .replace('us-test-1b', 'us-test-2b').replace('disabled-approved', 'dedicated-proxy');
  assert.deepEqual(validate(incomplete), [
    'logs', 'two healthy connectors in distinct AZs of one region', 'ecs-host/registry',
    'customer-service/payments', 'Facebook preview coverage matching the selected path',
  ]);
});

test('rejects malformed, unsafe, contradictory, and unknown records', () => {
  for (const invalid of [
    ...['https://ecs.example.test', 'user:password@ecs.example.test', 'ecs.example.test/path',
      'ecs.example.test?token=fake', '192.0.2.1', 'akia0123456789abcdef.example.test']
      .map(host => fixture.replace('ecs.example.test', host)),
    fixture.replace('udp\t7882', 'wss\t7882'),
    fixture.replace('udp\t7844', 'udp\t443'),
    fixture.replace('https\t443', 'https\t65536'),
    fixture.replace('ecs-host/lifecycle\tenabled', 'ecs-host/lifecycle\tunavailable'),
    fixture + 'check\tlogs\tverified\n',
    fixture + 'coverage\tunknown-service/new-feature\tdisabled\n',
    fixture + 'secret\tsynthetic-value\n',
  ]) assert.throws(() => validate(invalid), /Invalid|Destination requires/);
});

test('CLI exit statuses distinguish complete, incomplete and invalid without echoing input', () => {
  const run = input => spawnSync(process.execPath, [require.resolve('./validate-aws-canary-evidence.cjs')],
    { input, encoding: 'utf8' });
  const complete = run(fixture);
  assert.equal(complete.status, 0);
  assert.match(complete.stdout, /cloud behavior remains independently unverified/);
  assert.equal(run(fixture.replace('logs\tverified', 'logs\tunavailable')).status, 1);
  const invalid = run(fixture + 'secret\tsynthetic-value\n');
  assert.equal(invalid.status, 2);
  assert.doesNotMatch(invalid.stderr, /synthetic-value/);
});
