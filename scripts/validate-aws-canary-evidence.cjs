const { isIP } = require('node:net');

// Read redacted TSV from stdin. See the synthetic test fixture for the format.
// verified means owner-attested. This tool makes no network or cloud checks.
const checks = `ecs-registration ssm-secrets-bootstrap logs dns-cold-start
  inventory-reconciled registry-cold-pull registry-auth-and-layers direct-https-denied proxy-https-denied
  direct-tcp-dns-denied direct-udp-dns-denied feature-parity egress-rollback
  livekit-signaling livekit-media facebook-preview connector-failover connector-restored
  internal-origin internet-origin-denied origin-tls origin-header-overwrite
  missing-origin-header-denied wrong-origin-header-denied default-404
  target-health tunnel-health routed-api api-route-parity signed-webhooks
  websocket-upgrade origin-rollback`.trim().split(/\s+/);

const required = new Set([
  'ecs-host/lifecycle', 'ecs-host/operations', 'ecs-host/registry',
  'stream-service/livekit-signaling', 'ai-publisher-agent/livekit-signaling',
  'ai-publisher-agent/livekit-media',
  'cloudflared/tunnel',
]);
const conditional = new Set([
  'ecs-host/telemetry', 'ecs-host/sts-kms', 'ecs-host/patching',
  'stream-service/storage', 'stream-service/livekit-recording-layout',
  'ai-connector-service/ai-runtime', 'ai-connector-service/avatar',
  'customer-service/payments', 'customer-service/notifications',
  'auth-service/google', 'platform-connector-service/facebook',
  'platform-connector-service/facebook-preview', 'platform-connector-service/tiktok',
  'platform-connector-service/youtube', 'platform-connector-service/twitch',
  'platform-admin-service/external-providers', 'private-services/backend',
]);

const dnsLabel = '[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?';
const dnsName = new RegExp(`^(?:${dnsLabel}\\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`);
const credentialLabel = /^(?:akia|asia)[a-z0-9]{16}$|^sk-[a-z0-9-]{16,}$|^[a-f0-9]{32,}$/;
const statuses = new Set(['verified', 'unavailable']);
const choices = new Map([
  ['bootstrap', ['docker-proxy', 'private-ecr-mirror', 'unavailable']],
  ['preview', ['dedicated-proxy', 'disabled-approved', 'unavailable']],
  ['monitors', ['verified', 'unavailable', 'not-configured']],
]);

function validate(input) {
  const rows = input.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n');
  if (rows.shift() !== 'livento-staging-canary-v1') throw new Error('Invalid evidence header');
  const settings = new Map();
  const results = new Map();
  const connectors = new Map();
  const coverage = new Map();
  const destinations = new Map();

  for (const [index, line] of rows.entries()) {
    const [kind, ...fields] = line.split('\t');
    const [key, value, host, protocol, port] = fields;
    const requireRow = condition => {
      if (!condition) throw new Error(`Invalid or duplicate evidence at line ${index + 2}`);
    };
    switch (kind) {
      case 'choice':
        requireRow(fields.length === 2 && choices.get(key)?.includes(value) && !settings.has(key));
        settings.set(key, value);
        break;
      case 'check':
        requireRow(fields.length === 2 && checks.includes(key) && statuses.has(value) && !results.has(key));
        results.set(key, value);
        break;
      case 'connector':
        requireRow(fields.length === 2 && /^[a-z]{2}(?:-[a-z]+)+-[1-9][0-9]*[a-z]$/.test(key)
          && key.length <= 32 && statuses.has(value) && !connectors.has(key));
        connectors.set(key, value);
        break;
      case 'coverage':
        requireRow(fields.length === 2 && !coverage.has(key)
          && (required.has(key) || conditional.has(key))
          && (['enabled', 'unavailable'].includes(value) || (conditional.has(key) && value === 'disabled')));
        coverage.set(key, value);
        break;
      case 'destination': {
        requireRow(fields.length === 5 && (required.has(key) || conditional.has(key)));
        const allowedProtocol = key === 'cloudflared/tunnel' || key.endsWith('/livekit-media') ? ['tcp', 'udp']
          : key.endsWith('/livekit-signaling') ? ['https', 'wss'] : ['https', 'wss', 'tcp', 'udp'];
        requireRow(statuses.has(value)
          && host?.length <= 253 && dnsName.test(host) && !isIP(host)
          && !host.split('.').some(label => credentialLabel.test(label))
          && allowedProtocol.includes(protocol) && /^[1-9][0-9]{0,4}$/.test(port) && Number(port) <= 65535
          && (key !== 'cloudflared/tunnel' || port === '7844'));
        const entries = destinations.get(key) ?? new Map();
        const endpoint = `${host}:${port}/${protocol}`;
        requireRow(!entries.has(endpoint));
        entries.set(endpoint, value);
        destinations.set(key, entries);
        break;
      }
      default:
        requireRow(false);
    }
  }

  const unavailable = [];
  for (const key of choices.keys()) {
    if (!settings.has(key) || settings.get(key) === 'unavailable') unavailable.push(key);
  }
  for (const check of checks) {
    if (results.get(check) !== 'verified') unavailable.push(check);
  }
  if ([...connectors.values()].filter(value => value === 'verified').length < 2
    || [...connectors.values()].includes('unavailable')
    || new Set([...connectors.keys()].map(zone => zone.slice(0, -1))).size !== 1) {
    unavailable.push('two healthy connectors in distinct AZs of one region');
  }
  for (const key of [...required, ...conditional]) {
    const state = coverage.get(key);
    const entries = destinations.get(key);
    if (entries && state !== 'enabled') throw new Error(`Destination requires enabled coverage for ${key}`);
    if (!state || state === 'unavailable'
      || (state === 'enabled' && (!entries || [...entries.values()].includes('unavailable')))) {
      unavailable.push(key);
    }
  }
  const preview = coverage.get('platform-connector-service/facebook-preview');
  if ((settings.get('preview') === 'dedicated-proxy' && preview !== 'enabled')
    || (settings.get('preview') === 'disabled-approved' && preview !== 'disabled')) {
    unavailable.push('Facebook preview coverage matching the selected path');
  }
  return unavailable;
}

async function main() {
  try {
    const chunks = [];
    let size = 0;
    for await (const chunk of process.stdin) {
      size += chunk.length;
      if (size > 128 * 1024) throw new Error('Evidence exceeds the input size limit');
      chunks.push(chunk);
    }
    const unavailable = validate(Buffer.concat(chunks).toString('utf8'));
    if (unavailable.length) {
      console.error(`Unavailable or incomplete owner evidence:\n${unavailable.join('\n')}`);
      process.exitCode = 1;
      return;
    }
    console.log('Owner-attested staging checklist complete. Actual cloud behavior remains independently unverified.');
  } catch (error) {
    // Parser errors contain only static labels. Never echo submitted values.
    console.error(error instanceof Error && /^(Invalid |Destination requires |Evidence exceeds )/.test(error.message)
      ? error.message : 'Unable to read staging evidence');
    process.exitCode = 2;
  }
}

if (require.main === module) main();
module.exports = { validate };
