// Input is the JSON chunk of each Studio character GLB as <key>.json and its external buffers in textures/.
import { createHash } from 'node:crypto';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';

const [source, out] = process.argv.slice(2);
if (!source || !out) throw new Error('Usage: node scripts/warfarin/surfaces.mjs <source> <output>');
const catalog = JSON.parse(await readFile(new URL('../../internal/mod/character/data/efmi.json', import.meta.url)));
const faceIndex = new URL('../../internal/tools/model_viewer/efmi_faces/materials.json', import.meta.url);
const faces = new Set(Object.values(JSON.parse(await readFile(faceIndex))));
const specialCloth = ['Qpnn', 'Qqly', 'Qmsj', 'Qpgd', 'Qbgu', 'Qn7l', 'Q8z5', 'Q9ch', 'Qrqu'];
const textures = new Map();
const characters = {};
await mkdir(out, { recursive: true });
for (const { key, id } of catalog.characters) {
  const gltf = JSON.parse(await readFile(path.join(source, key + '.json')));
  const materials = {};
  for (const { name, extras, pbrMetallicRoughness } of gltf.materials) {
    const index = pbrMetallicRoughness?.baseColorTexture?.index;
    if (index == null || !['Qpgh', 'Qktu', 'Qebg', 'Qxkp'].includes(extras?.shader)) continue;
    const texture = gltf.textures[index];
    const image = gltf.images[texture.extensions?.EXT_texture_webp?.source ?? texture.source];
    const { floats: f, colors, textures: slots } = extras;
    const surface = {
      shadowBrightness: f.Queh ?? 0.5,
      shadowSaturation: f.Q7u8 ?? 1,
      specular: f.Qj88 ?? 1,
      smoothness: f.Qove ?? 0.5,
      metallic: f.Qcrw ?? 0,
    };
    if (f.Qmg6 === 1 && slots.Qtvf != null) surface.shadowLUT = true;
    if (extras.shader === 'Qpgh' && !specialCloth.some((key) => f[key])) {
      surface.metallicWorkflow = true;
      if (f.Q40d !== 1) surface.noRamp = true;
    }
    if (extras.shader === 'Qxkp' && f.Qyaa === 1) {
      surface.iris = {
        outer: colors.Qbro.slice(0, 3),
        highlight: colors.Q0ds.slice(0, 3),
        normalScale: f.Q7b1 ?? 1,
      };
      if (f.Qmnj === 1 && slots.Qaai != null) surface.iris.matcap = colors.Qt8d;
    }
    if (!faces.has(image.name)) {
      const view = gltf.bufferViews[image.bufferView];
      const hash = path.posix.basename(gltf.buffers[view.buffer].uri);
      if (!/^[0-9a-f]{16}$/.test(hash) || !/^\w+$/.test(image.name)) throw new Error(name);
      if (textures.has(image.name) && textures.get(image.name) !== hash) throw new Error(image.name);
      if (!textures.has(image.name)) {
        const bytes = await readFile(path.join(source, 'textures', hash));
        if (createHash('sha256').update(bytes).digest('hex').slice(0, 16) !== hash) throw new Error(hash);
        const start = view.byteOffset ?? 0;
        const data = bytes.subarray(start, start + view.byteLength);
        if (data.length !== view.byteLength || data.toString('ascii', 8, 12) !== 'WEBP') throw new Error(name);
        await writeFile(path.join(out, image.name + '.webp'), data);
        textures.set(image.name, hash);
      }
    }
    surface.baseColor = image.name;
    materials[name] = surface;
  }
  characters[id] = materials;
}
await writeFile(path.join(out, 'materials.json'), JSON.stringify(characters, null, 2) + '\n');
