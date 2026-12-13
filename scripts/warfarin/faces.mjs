// Arknights: Endfield (c) Hypergryph / GRYPHLINE. Source: https://studio.warfarin.wiki
// Warfarin keeps the head colours in glTF baseColorTexture, outside the shader slots in hosted originals.
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { parseGLB, readBatch } from '../character-gltf.mjs';
import { glbImages, partRole } from '../import-character-original.mjs';

const [out, ...batches] = process.argv.slice(2);
if (!out || !batches.length) throw new Error('Usage: node scripts/warfarin/faces.mjs <output> <original.bin.gz> ...');
await mkdir(out, { recursive: true });
const materials = new Map();
for (const batch of batches) {
  for (const { game, files } of readBatch(await readFile(batch)).values()) {
    if (game !== 'efmi') continue;
    const model = parseGLB(files.get('model.glb'));
    const { json } = model;
    const images = glbImages(model, ({ uri }) => files.get(`textures/${path.basename(uri)}`));
    for (const mesh of json.meshes) {
      for (const { material } of mesh.primitives) {
        const { name, pbrMetallicRoughness } = json.materials[material];
        const index = pbrMetallicRoughness?.baseColorTexture?.index;
        const role = partRole(game, mesh.name, json.materials[material]);
        if (index == null || role === 'body' || role === 'overlay') continue;
        const texture = json.textures[index];
        const image = json.images[texture.extensions?.EXT_texture_webp?.source ?? texture.source];
        if (!/^\w+$/.test(image.name)) throw new Error(`Unexpected image name: ${image.name}`);
        if (materials.has(name)) {
          if (materials.get(name) !== image.name) throw new Error(`Conflicting base colours for ${name}`);
          continue;
        }
        const data = images.get(image.name);
        if (data.toString('ascii', 8, 12) !== 'WEBP') throw new Error(image.name);
        await writeFile(path.join(out, image.name + '.webp'), data);
        materials.set(name, image.name);
      }
    }
  }
}
await writeFile(path.join(out, 'materials.json'), JSON.stringify(Object.fromEntries([...materials].sort()), null, 2) + '\n');
