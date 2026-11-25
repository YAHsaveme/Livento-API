const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { test } = require('node:test');
const { splitRelease } = require('./split-release-images.cjs');

const read = path => readFileSync(path, 'utf8');
const terraform = read('infrastructure/modules/ecs-services/locals.tf');
const cd = read('.github/workflows/cd.yml');
const [scan, publish] = [...cd.matchAll(/matrix:\s+service:\r?\n((?: +-[^\r\n]+\r?\n)+)/g)]
  .map(match => [...match[1].matchAll(/- ([a-z0-9-]+)/g)].map(service => service[1]).sort());
const repository = 'ghcr.io/yahsaveme/livento-api';
const digest = '@sha256:' + 'a'.repeat(64);
const refs = publish.map(service => repository + '/' + service + digest);
const manifest = refs.join('\n') + '\n';

test('published and scanned sets match the ECS and S1 release consumers', () => {
  assert.deepEqual(scan, publish);
  const result = splitRelease(manifest, terraform, repository);
  assert.equal(publish.length, 14);
  assert.equal(Object.keys(result.imageRefs).length, 13);
  assert.equal(result.adminRef, repository + '/platform-admin-service' + digest);
  assert.deepEqual(result, splitRelease(refs.toReversed().join('\r\n'), terraform, repository));
});

test('rejects missing, extra, duplicate, foreign, or mutable references', () => {
  for (const invalid of [
    refs.slice(1).join('\n'),
    manifest + repository + '/unpublished' + digest,
    manifest + refs[0],
    manifest.replace(repository, 'ghcr.io/other/project'),
    manifest.replace(digest, ':latest'),
  ]) assert.throws(() => splitRelease(invalid, terraform, repository));
});

test('preview defaults use the API namespace and reference published services', () => {
  const compose = read('deployments/free-preview/compose.yaml');
  const images = [...compose.matchAll(/image: \$\{LIVENTO_IMAGE_REPOSITORY:-([^}]+)\}\/([\w-]+):/g)];
  const expectedPreview = publish.filter(service => service !== 'ai-publisher-agent');
  assert.deepEqual(images.map(([, , service]) => service).sort(), expectedPreview);
  for (const [, namespace, service] of images) {
    assert.equal(namespace, repository);
    assert.ok(publish.includes(service), service);
  }
  assert.ok(read('deployments/free-preview/.env.example').split(/\r?\n/).includes('LIVENTO_IMAGE_REPOSITORY=' + repository));
  assert.ok(read('deployments/free-preview/configure-secrets.sh').includes('\${LIVENTO_IMAGE_REPOSITORY:-' + repository + '}'));
});
