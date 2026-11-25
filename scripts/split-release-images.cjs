const { readFileSync, writeFileSync } = require('node:fs');
const { join } = require('node:path');

function splitRelease(manifest, terraform, repository) {
  const declaration = terraform.match(/\bexpected_services\s*=\s*toset\(\[([\s\S]*?)\]\)/);
  if (!declaration || !/^\s*(?:"[a-z0-9-]+"\s*,\s*)+$/.test(declaration[1])) {
    throw new Error('Invalid Terraform expected_services declaration');
  }
  const services = [...declaration[1].matchAll(/"([a-z0-9-]+)"/g)].map(match => match[1]);
  const admin = 'platform-admin-service';
  const expected = new Set([...services, admin]);
  if (expected.size !== services.length + 1) throw new Error('Duplicate expected service');

  const refs = new Map();
  if (!/^[a-z0-9.-]+(?::[0-9]+)?(?:\/[a-z0-9]+(?:[._-][a-z0-9]+)*)+$/.test(repository)) {
    throw new Error('Invalid image repository');
  }
  for (const ref of manifest.replace(/\r?\n$/, '').split(/\r?\n/)) {
    const match = ref.slice(repository.length + 1).match(/^([a-z0-9-]+)@sha256:[a-f0-9]{64}$/);
    if (!ref.startsWith(repository + '/') || !match || !expected.delete(match[1])) {
      throw new Error('Unexpected, duplicate or invalid image reference');
    }
    refs.set(match[1], ref);
  }
  if (expected.size) throw new Error('Missing release images: ' + [...expected].sort().join(', '));
  return {
    imageRefs: Object.fromEntries(services.sort().map(service => [service, refs.get(service)])),
    adminRef: refs.get(admin),
  };
}

if (require.main === module) {
  const [directory, repository] = process.argv.slice(2);
  if (!directory || !repository) throw new Error('Usage: node scripts/split-release-images.cjs RELEASE_DIR IMAGE_REPOSITORY');
  const terraform = readFileSync(join(__dirname, '../infrastructure/modules/ecs-services/locals.tf'), 'utf8');
  const manifest = readFileSync(join(directory, 'livento-images.txt'), 'utf8');
  const { imageRefs, adminRef } = splitRelease(manifest, terraform, repository);
  writeFileSync(join(directory, 'ecs-image-refs.tfvars.json'), JSON.stringify({ image_refs: imageRefs }, null, 2) + '\n');
  writeFileSync(join(directory, 'platform-admin-service.image'), adminRef + '\n');
}

module.exports = { splitRelease };
