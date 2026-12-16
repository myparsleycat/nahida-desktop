// Converts extracted original character models into the files the model viewer downloads to fill parts and textures a
// mod does not ship, keyed by the character catalog's ids, and writes an index with each model file's size and SHA-256.
//
// Sources of the input batches: Genshin Impact, Honkai: Star Rail and Zenless Zone
// Zero from skowt.cc's 3D viewer, Arknights: Endfield from studio.warfarin.wiki; Wuthering Waves batches come from
// scripts/convert-character-wwmi.mjs. Each batch holds, per character:
//   <game>/<key>/model.glb           the source model with every mesh attribute, its materials and (skowt, Wuthering
//                                    Waves) images
//   <game>/<key>/toon.glb            (skowt) the material textures that model.glb does not embed
//   <game>/<key>/props.glb           (skowt) the props the character holds, as a glTF of their own
//   <game>/<key>/textures/<hash>     (Warfarin) the external image buffers model.glb references
//   <game>/<key>/meta.json           source names and the meshes the source hides, such as the other form of a
//                                    character whose forms share one model; those meshes are left out
//
// Each character becomes <game>/<id>.<sha12>.glb.gz: the skeleton, the skins, every skinned primitive with indices and
// all of its attributes (joints and weights folded to the four strongest influences), and one material per source
// material whose extras name the texture of each shader slot. A primitive keeps its shape keys as POSITION morph
// targets with the mesh's default weights; its mesh's extras name them and, for skowt, list the ones that close
// the eyes. Textures are written once as textures/<sha12>.webp,
// shared between characters, and referenced by file, size and SHA-256. skowt splits some images into a colour image
// (<name> or <name>.rgb) and a lossless alpha image (<name>.alpha) whose red channel is the alpha; the reference keeps
// both and says which channel holds the alpha. Animated props with embedded textures are stored at
// <game>/<id>.props.<sha12>.glb.gz, and the index row names it as `props`.
//
// Usage: node scripts/import-character-original.mjs <raw-dir> <out-dir> [index.json]
//
// The index goes to <out-dir>/index.json and, when given, to index.json; an index already at index.json keeps the rows
// of the games this run does not import.

import { createHash } from 'node:crypto';
import { mkdir, readdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import process from 'node:process';
import { gzipSync } from 'node:zlib';

import { parseGLB, readAccessor, readBatch, writeIndex, Writer } from './character-gltf.mjs';
import { convertAnimation, FPS } from './import-character-motion.mjs';
import { bakeEmitter, emitterSettings } from './skowt/effects.mjs';

// skowt names both Trailblazers and both March 7th forms alike; their material names tell them apart.
const ALIASES = [
  { key: /^trailblazer#\d$/, material: /PlayerGirl/, id: 'stelle' },
  { key: /^trailblazer#\d$/, material: /PlayerBoy/, id: 'caelus' },
  { key: /^march-7th#\d$/, material: /^Mar_7th_00_/, id: 'march-7th' },
  { key: /^march-7th#\d$/, material: /^Mar_7th_10_/, id: 'march-7th-the-hunt' },
];

// Warfarin's shadow overlay shader: eye and hair shadow cards drawn translucent over the face.
const EFMI_OVERLAY_SHADER = 'Q8fb';

const SKIN_ATTRIBUTES = new Set(['JOINTS_0', 'JOINTS_1', 'WEIGHTS_0', 'WEIGHTS_1']);
const SCALE = { 5120: 127, 5121: 255, 5122: 32767, 5123: 65535 };
const TYPED = { 5120: Int8Array, 5121: Uint8Array, 5122: Int16Array, 5123: Uint16Array };

function sha256(bytes) {
  return createHash('sha256').update(bytes).digest('hex');
}

export function partRole(game, meshName, material) {
  if (game === 'efmi' && material?.extras?.shader === EFMI_OVERLAY_SHADER) {
    return 'overlay';
  }
  const name = `${meshName} ${material?.name ?? ''}`.toLowerCase();
  if (name.includes('brow')) {
    return 'brow';
  }
  if (/eye|iris|pupil/.test(name)) {
    return 'eye';
  }
  if (/mouth|teeth|tongue/.test(name)) {
    return 'mouth';
  }
  if (name.includes('face')) {
    return 'face';
  }
  if (name.includes('hair') || (game === 'wwmi' && /bangs?\d*(?:\s|$)/.test(name))) {
    return 'hair';
  }
  return 'body';
}

function hasAlphaChunk(bytes) {
  for (let offset = 12; offset + 8 <= bytes.length; ) {
    const id = String.fromCharCode(...bytes.subarray(offset, offset + 4));
    if (id === 'ALPH') {
      return true;
    }
    const size = new DataView(bytes.buffer, bytes.byteOffset + offset + 4, 4).getUint32(0, true);
    offset += 8 + size + (size & 1);
  }
  return false;
}

function isWebP(bytes) {
  const text = String.fromCharCode(...bytes.subarray(0, 4)) + String.fromCharCode(...bytes.subarray(8, 12));
  return text === 'RIFFWEBP';
}

class TextureStore {
  constructor(outDir) {
    this.outDir = outDir;
    this.written = new Map();
    this.bytes = 0;
  }

  async add(bytes) {
    if (!isWebP(bytes)) {
      throw new Error('texture is not WebP');
    }
    const digest = sha256(bytes);
    const file = `textures/${digest.slice(0, 12)}.webp`;
    if (!this.written.has(file)) {
      await mkdir(path.join(this.outDir, 'textures'), { recursive: true });
      await writeFile(path.join(this.outDir, file), bytes);
      this.written.set(file, digest);
      this.bytes += bytes.length;
    } else if (this.written.get(file) !== digest) {
      throw new Error(`${file}: prefix collision`);
    }
    return { file, size: bytes.length, sha256: digest };
  }
}

export function glbImages(glb, external) {
  const images = new Map();
  for (const image of glb.json.images ?? []) {
    if (image.bufferView == null || image.name == null) {
      continue;
    }
    const view = glb.json.bufferViews[image.bufferView];
    const buffer = view.buffer ?? 0;
    const data = buffer === 0 ? glb.bin : external(glb.json.buffers[buffer]);
    images.set(image.name, data.subarray(view.byteOffset ?? 0, (view.byteOffset ?? 0) + view.byteLength));
  }
  return images;
}

async function skowtTexture(images, name, store) {
  const base = images.get(name);
  const rgb = images.get(`${name}.rgb`);
  const alpha = images.get(`${name}.alpha`);
  const color = rgb ?? base;
  if (!color) {
    return null;
  }
  const ref = { name, color: await store.add(color) };
  if (alpha) {
    ref.alpha = { ...(await store.add(alpha)), channel: 'r' };
  } else if (rgb && base && hasAlphaChunk(base)) {
    ref.alpha = { ...(await store.add(base)), channel: 'a' };
  }
  return ref;
}

async function convertMaterials(game, model, indices, images, store) {
  const json = model.json;
  const materials = [];
  for (const material of indices.map((index) => json.materials[index])) {
    const textures = {};
    if (game === 'efmi' || game === 'wwmi') {
      const slots = { ...material.extras?.textures };
      if (game === 'efmi' && material.pbrMetallicRoughness?.baseColorTexture) {
        slots.baseColorTexture = material.pbrMetallicRoughness.baseColorTexture.index;
      }
      for (const [slot, index] of Object.entries(slots)) {
        const texture = json.textures?.[index];
        const source = texture?.source ?? texture?.extensions?.EXT_texture_webp?.source;
        const name = json.images?.[source]?.name;
        const bytes = name != null ? images.get(name) : null;
        if (bytes) {
          textures[slot] = { name, color: await store.add(bytes) };
        }
      }
    } else {
      for (const [slot, name] of Object.entries(material.extras?.game?.textures ?? {})) {
        const ref = await skowtTexture(images, name, store);
        if (ref) {
          textures[slot] = ref;
        }
      }
    }
    const extras = { textures };
    if (material.extras?.effect) extras.effect = material.extras.effect;
    if ((game === 'efmi' || game === 'wwmi') && material.extras?.shader) {
      extras.shader = material.extras.shader;
    }
    if (game !== 'efmi' && material.extras?.game?.shaderName) {
      extras.shader = material.extras.game.shaderName;
    }
    materials.push({ name: material.name, extras });
  }
  return materials;
}

function writeAttribute(model, writer, accessorIndex, name) {
  const accessor = model.json.accessors[accessorIndex];
  const values = readAccessor(model, accessorIndex);
  if (accessor.componentType === 5126 || !accessor.normalized) {
    return writer.floats(values, accessor.type, name === 'POSITION');
  }
  const scale = SCALE[accessor.componentType];
  const data = TYPED[accessor.componentType].from(values, (v) => Math.round(v * scale));
  return writer.add(data, {
    componentType: accessor.componentType,
    normalized: true,
    count: accessor.count,
    type: accessor.type,
  });
}

function writeSkinning(model, writer, attributes, count) {
  const j0 = readAccessor(model, attributes.JOINTS_0);
  const w0 = readAccessor(model, attributes.WEIGHTS_0);
  const j1 = attributes.JOINTS_1 != null ? readAccessor(model, attributes.JOINTS_1) : null;
  const w1 = attributes.WEIGHTS_1 != null ? readAccessor(model, attributes.WEIGHTS_1) : null;
  const joints = new Uint16Array(count * 4);
  const weights = new Uint8Array(count * 4);
  let maxJoint = 0;
  for (let i = 0; i < count; i++) {
    const influences = [];
    for (let k = 0; k < 4; k++) {
      influences.push([j0[i * 4 + k], w0[i * 4 + k]]);
      if (j1) {
        influences.push([j1[i * 4 + k], w1[i * 4 + k]]);
      }
    }
    influences.sort((a, b) => b[1] - a[1]);
    const top = influences.slice(0, 4);
    const sum = top.reduce((s, [, w]) => s + w, 0);
    // A vertex without weights keeps none, so the viewer leaves it at rest instead of binding it to a joint.
    const bytes = top.map(([, w]) => (sum > 0 ? Math.round((w / sum) * 255) : 0));
    if (sum > 0) {
      bytes[0] += 255 - bytes.reduce((s, w) => s + w, 0);
    }
    top.forEach(([joint], k) => {
      joints[i * 4 + k] = joint;
      maxJoint = Math.max(maxJoint, joint);
    });
    weights.set(bytes, i * 4);
  }
  return {
    JOINTS_0:
      maxJoint < 256
        ? writer.add(Uint8Array.from(joints), { componentType: 5121, count, type: 'VEC4' })
        : writer.add(joints, { componentType: 5123, count, type: 'VEC4' }),
    WEIGHTS_0: writer.add(weights, { componentType: 5121, normalized: true, count, type: 'VEC4' }),
  };
}

/** @typedef {{vertices: number, triangles: number, targets: number, textures: number, textureBytes: number}} ModelStats */

/** @param {ModelStats} stats */
function convertMeshes(game, model, writer, stats, hidden, props = false) {
  const json = model.json;
  const meshes = [];
  const map = new Map();
  // Primitives of one source mesh often share their vertex accessors; each is written once.
  const written = new Map();
  const once = (key, write) => {
    if (!written.has(key)) {
      written.set(key, write());
    }
    return written.get(key);
  };
  for (const node of json.nodes) {
    if (node.mesh == null || node.skin == null || map.has(node.mesh) || hidden.has(json.meshes[node.mesh].name)) {
      continue;
    }
    const mesh = json.meshes[node.mesh];
    const primitives = [];
    for (const primitive of mesh.primitives) {
      const { attributes } = primitive;
      const rigid = attributes.JOINTS_0 == null || attributes.WEIGHTS_0 == null;
      if (attributes.POSITION == null || (rigid && !props)) {
        continue;
      }
      if (primitive.indices == null) {
        throw new Error(`${mesh.name}: primitive without indices`);
      }
      if ((primitive.mode ?? 4) !== 4) {
        throw new Error(`${mesh.name}: primitive mode ${primitive.mode}`);
      }
      const count = json.accessors[attributes.POSITION].count;
      const out = {};
      for (const [name, index] of Object.entries(attributes)) {
        if (!SKIN_ATTRIBUTES.has(name)) {
          out[name] = once(`${name}:${index}`, () => writeAttribute(model, writer, index, name));
        }
      }
      const skinKey = ['JOINTS_0', 'WEIGHTS_0', 'JOINTS_1', 'WEIGHTS_1'].map((name) => attributes[name]).join(',');
      if (rigid) {
        const weights = new Uint8Array(count * 4);
        for (let i = 0; i < count; i++) weights[i * 4] = 255;
        out.JOINTS_0 = writer.add(new Uint8Array(count * 4), { componentType: 5121, count, type: 'VEC4' });
        out.WEIGHTS_0 = writer.add(weights, { componentType: 5121, normalized: true, count, type: 'VEC4' });
      } else {
        Object.assign(out, once(`skin:${skinKey}`, () => writeSkinning(model, writer, attributes, count)));
      }

      const indices = readAccessor(model, primitive.indices);
      const maxIndex = indices.reduce((m, v) => Math.max(m, v), 0);
      if (maxIndex >= count) {
        throw new Error(`${mesh.name}: index ${maxIndex} past ${count} vertices`);
      }
      const indexAccessor =
        count <= 65536
          ? writer.add(Uint16Array.from(indices), { componentType: 5123, count: indices.length, type: 'SCALAR' })
          : writer.add(Uint32Array.from(indices), { componentType: 5125, count: indices.length, type: 'SCALAR' });
      const material = json.materials?.[primitive.material];
      const converted = {
        attributes: out,
        indices: indexAccessor,
        material: primitive.material,
        extras: { role: props ? 'body' : partRole(game, mesh.name, material) },
      };
      if (primitive.targets?.length) {
        converted.targets = primitive.targets.map((target, k) => {
          if (target.POSITION == null) {
            throw new Error(`${mesh.name}: shape key ${k} has no POSITION`);
          }
          return {
            POSITION: once(`target:${target.POSITION}`, () =>
              writer.floats(readAccessor(model, target.POSITION), 'VEC3', false),
            ),
          };
        });
        stats.targets += primitive.targets.length;
      }
      primitives.push(converted);
      if (!written.has(`counted:${attributes.POSITION}`)) {
        written.set(`counted:${attributes.POSITION}`, true);
        stats.vertices += count;
      }
      stats.triangles += indices.length / 3;
    }
    if (primitives.length === 0) {
      continue;
    }
    const out = { name: mesh.name, primitives };
    const names = mesh.extras?.targetNames;
    if (primitives.some((primitive) => primitive.targets)) {
      const count = primitives.find((primitive) => primitive.targets).targets.length;
      if (!Array.isArray(names) || names.length !== count) {
        throw new Error(`${mesh.name}: ${count} shape keys but ${names?.length ?? 0} names`);
      }
      out.extras = { targetNames: names };
      if (mesh.weights?.some((weight) => weight !== 0)) {
        if (mesh.weights.length !== count) {
          throw new Error(`${mesh.name}: ${count} shape keys but ${mesh.weights.length} default weights`);
        }
        out.weights = mesh.weights;
      }
      const blink = (mesh.extras?.blink ?? mesh.extras?.skowt?.blink)?.filter((name) => names.includes(name));
      if (blink?.length) {
        out.extras.blink = blink;
      }
    }
    meshes.push(out);
    map.set(node.mesh, meshes.length - 1);
  }
  return { meshes, map };
}

/** @returns {Promise<{glb: Uint8Array, stats: ModelStats}>} */
async function convertCharacter(game, id, files, store) {
  const meta = JSON.parse(new TextDecoder().decode(files.get('meta.json')));
  const model = parseGLB(files.get('model.glb'));
  const external = (buffer) => {
    const hash = buffer.uri?.split('/').pop();
    const bytes = hash != null ? files.get(`textures/${hash}`) : null;
    if (!bytes) {
      throw new Error(`missing external buffer ${buffer.uri}`);
    }
    return bytes;
  };
  const images = glbImages(model, external);
  if (files.has('toon.glb')) {
    for (const [name, bytes] of glbImages(parseGLB(files.get('toon.glb')), external)) {
      if (!images.has(name)) {
        images.set(name, bytes);
      }
    }
  }
  return convertModel(game, id, model, meta, images, store);
}

async function convertModel(game, id, model, meta, images, store, emitters = []) {
  const props = !store;
  for (const accessor of model.json.accessors) {
    if (accessor.bufferView != null && (model.json.bufferViews[accessor.bufferView].buffer ?? 0) !== 0) {
      throw new Error('accessor outside the GLB buffer');
    }
  }

  const writer = new Writer();
  const embedded = {};
  if (props) {
    store = {
      add(bytes) {
        const digest = sha256(bytes);
        const file = `textures/${digest.slice(0, 12)}.webp`;
        embedded[file] ??= writer.view(bytes);
        return { file, size: bytes.length, sha256: digest };
      },
    };
  }
  /** @type {ModelStats} */
  const stats = { vertices: 0, triangles: 0, targets: 0, textures: 0, textureBytes: 0 };
  const settings = {};
  for (const [particles, { windows, targets }] of emitters) {
    const variants = particles.renderer?.mode === 4 ? targets.length : 1;
    const clips = bakeEmitter(particles, windows, writer, variants);
    for (const name of Object.keys(windows)) {
      const accessors = clips.map((tracks) => tracks[name]).filter((index) => index != null);
      if (!accessors.length) continue;
      const emitter = emitterSettings(particles, name, variants);
      if (!Object.keys(emitter).length) continue;
      if (emitter.maxParticles && accessors.length > 1) emitter.group = accessors[0] + 1;
      for (const accessor of accessors) settings[accessor] = emitter;
    }
    for (const [i, node] of targets.entries()) {
      const tracks = clips[variants === 1 ? 0 : i];
      if (Object.keys(tracks).length) node.extras.effect.clips = tracks;
      else delete node.mesh;
    }
  }
  const nodes = model.json.nodes.map((node) => {
    const out = {};
    for (const key of ['name', 'translation', 'rotation', 'scale', 'matrix', 'children']) {
      if (node[key] != null) {
        out[key] = node[key];
      }
    }
    if (props && node.extras) out.extras = node.extras;
    return out;
  });
  const { meshes, map } = convertMeshes(game, model, writer, stats, new Set(meta.hidden ?? []), props);
  model.json.nodes.forEach((node, index) => {
    if (node.mesh != null && map.has(node.mesh)) {
      nodes[index].mesh = map.get(node.mesh);
      nodes[index].skin = node.skin;
    }
  });
  const skins = (model.json.skins ?? []).map((skin) => {
    const out = { joints: skin.joints };
    if (skin.inverseBindMatrices != null) {
      out.inverseBindMatrices = writer.floats(readAccessor(model, skin.inverseBindMatrices), 'MAT4', false);
    }
    if (skin.skeleton != null) {
      out.skeleton = skin.skeleton;
    }
    return out;
  });
  // Only the kept meshes' materials are written, so the textures of a hidden mesh are neither stored nor downloaded.
  const used = [...new Set(meshes.flatMap((mesh) => mesh.primitives.map((primitive) => primitive.material)))]
    .filter((index) => index != null)
    .sort((a, b) => a - b);
  for (const primitive of meshes.flatMap((mesh) => mesh.primitives)) {
    if (primitive.material != null) {
      primitive.material = used.indexOf(primitive.material);
    }
  }
  const materials = await convertMaterials(game, model, used, images, store);

  const json = {
    asset: { version: '2.0', generator: 'nahida-desktop import-character-original' },
    extras: { format: 1, game, character: id, source: meta.source, sourceName: meta.name },
    scene: 0,
    scenes: model.json.scenes ?? [{ nodes: [0] }],
    nodes,
    meshes,
    materials,
    skins,
  };
  if (props) {
    json.extras = { format: 3, game, character: id, fps: FPS, embedded };
    if (Object.keys(settings).length) json.extras.emitters = settings;
    json.animations = [];
    const counts = { droppedChannels: 0, restChannels: 0, weightChannels: 0 };
    for (const clip of model.json.animations ?? []) {
      const { animation } = convertAnimation(model, clip, null, nodes, writer, counts, new Set());
      if (animation.channels.length) json.animations.push(animation);
    }
  }
  const textureBytes = new Map();
  for (const material of materials) {
    for (const ref of Object.values(material.extras.textures)) {
      for (const part of [ref.color, ref.alpha]) {
        if (part) {
          textureBytes.set(part.file, part.size);
        }
      }
    }
  }
  stats.textures = textureBytes.size;
  stats.textureBytes = [...textureBytes.values()].reduce((s, n) => s + n, 0);
  return { glb: writer.glb(json), stats };
}

function convertPropMesh(json, mesh, isEffect) {
  const primitives = [];
  for (const primitive of mesh.primitives) {
    const material = json.materials?.[primitive.material];
    const game = material?.extras?.game;
    const slots = game?.textures;
    const shader = game?.shaderName;
    const blended = game?.blend?.zwrite === 0 && [1, 10].includes(game.blend.dst);
    const propEffect = blended && (slots?._BaseTex || shader?.includes('/Particles/') || shader?.includes('/Effects/'));
    if (!isEffect && !propEffect) {
      primitives.push(primitive);
      continue;
    }

    const fallback = !isEffect ? slots?._PatternTex ?? slots?._Matcap : undefined;
    const base = slots?._BaseTex ?? slots?._MainTex ?? slots?._SmokeShapeTex ?? fallback;
    if (!base || shader?.includes('Distortion') || shader?.includes('/Decal')) continue;
    const f = game.floats ?? {};
    const tint = game.colors?._MainColor ?? [1, 1, 1, 1];
    const brightness = f._ColorBrightness ?? f._EmissionIntensity ?? 1;
    const smoke = base === slots._SmokeShapeTex;
    // SpiritWolf stores opacity separately and can leave the colour's alpha at zero.
    const alpha = shader === 'miHoYo/Effects/SpiritWolf' ? f._Opacity ?? 1 : tint[3];
    const opacity = alpha * (smoke ? 1 : f._AlphaBrightness ?? 1) * (f._Alpha ?? 1);
    const effect = {
      additive: game.blend?.dst === 1,
      tint: tint.map((v, k) => k < 3 ? v * brightness : opacity),
      alpha: f._BaseTexAlphaChannelSwitch ?? (smoke || (!isEffect && !slots._BaseTex) ? 3 : 0),
      scroll: [f._BaseTex_Uspeed ?? 0, f._BaseTex_Vspeed ?? 0],
      order: game.renderQueue ?? 3000,
    };
    if (smoke) effect.smoke = true;
    const textures = { _MainTex: base };
    const mask = slots._MaskTex ?? (!isEffect && slots._MaskTexture);
    if (mask && f._MaskTexToggle !== 0) {
      textures._MaskTex = mask;
      effect.mask = f._MaskTexChannelSwitch ?? 0;
    }
    const extras = { effect, game: { shaderName: game.shaderName, textures } };
    const index = json.materials.push({ name: material.name, extras }) - 1;
    primitives.push({ ...primitive, material: index });
  }
  if (primitives.length) return json.meshes.push({ ...mesh, primitives }) - 1;
}

export async function convertProps(game, id, bytes, meta) {
  const model = parseGLB(bytes);
  const { json, bin } = model;
  const roots = json.scenes[json.scene ?? 0].nodes.filter((i) =>
    json.nodes[i].name?.startsWith('prop_') || json.nodes[i].extras?.skowt?.fx?.moves);
  if (!roots.length) return;

  const { MeshoptDecoder } = await import('meshoptimizer');
  await MeshoptDecoder.ready;
  const buffers = new Writer();
  for (const view of json.bufferViews) {
    const packed = view.extensions?.EXT_meshopt_compression;
    const source = packed ?? view;
    if (source.buffer) throw new Error('external prop buffer');
    const offset = source.byteOffset ?? 0;
    const data = bin.subarray(offset, offset + source.byteLength);
    let decoded = data;
    if (packed) {
      decoded = new Uint8Array(view.byteLength);
      MeshoptDecoder.decodeGltfBuffer(decoded, packed.count, packed.byteStride, data, packed.mode, packed.filter);
    }
    const index = buffers.view(decoded);
    Object.assign(view, buffers.bufferViews[index]);
  }
  model.bin = Buffer.concat(buffers.chunks);

  // An attachment can occur more than once with the same name, each with its own visibility track.
  const indices = new Map();
  const nodes = [];
  const skins = [];
  const effects = new Map();
  const props = new Map();
  const emitters = new Map();
  const groups = new Map();
  const visit = (i, windows, emitter) => {
    if (indices.has(i)) throw new Error('shared prop node');
    const node = json.nodes[i];
    const { fx, particles } = node.extras?.skowt ?? {};
    node.extras = node.extras?.attach ? { attach: node.extras.attach } : undefined;
    if (fx?.moves) {
      windows = {};
      groups.set(fx, [nodes.length]);
      node.extras = { ...node.extras, moves: windows };
    }
    emitter = particles ?? emitter;
    if (node.mesh != null) {
      const mesh = json.meshes[node.mesh];
      const variants = windows ? effects : props;
      if (!variants.has(mesh)) variants.set(mesh, convertPropMesh(json, mesh, Boolean(windows)));
      node.mesh = variants.get(mesh);
      if (windows && node.mesh != null) {
        node.extras = { ...node.extras, effect: {} };
        if (emitter) {
          if (!emitters.has(emitter)) emitters.set(emitter, { windows, targets: [] });
          emitters.get(emitter).targets.push(node);
        }
      }
    }
    const index = nodes.push(node) - 1;
    indices.set(i, index);
    if (node.children) node.children = node.children.map((j) => visit(j, windows, emitter));
    if (node.mesh != null) {
      const skin = node.skin == null ? { joints: [i] } : json.skins[node.skin];
      node.skin = skins.push({ ...skin }) - 1;
    }
    return index;
  };
  json.scenes = [{ nodes: roots.map((i) => visit(i)) }];
  json.nodes = nodes;
  json.skins = skins;
  for (const skin of skins) {
    skin.joints = skin.joints.map((i) => indices.get(i));
    if (skin.joints.includes(undefined)) throw new Error('prop joint outside hierarchy');
    delete skin.skeleton;
  }
  for (const clip of json.animations ?? []) {
    clip.channels = clip.channels.filter((c) => indices.has(c.target.node));
    for (const channel of clip.channels) channel.target.node = indices.get(channel.target.node);
  }
  // Some clips animate only children, leaving the zero-scale root to the metadata's visibility window.
  for (const root of json.scenes[0].nodes) {
    if (nodes[root].extras?.moves) continue;
    const name = nodes[root].name.slice('prop_'.length);
    const prop = meta.props?.find((p) => p.slug === name) ??
      meta.props?.find((p) => p.slug === name.replace(/_\d+$/, ''));
    if (!prop) continue;
    if (!groups.has(prop)) groups.set(prop, []);
    groups.get(prop).push(root);
  }
  for (const [prop, group] of groups) {
    for (const root of group) {
      const node = nodes[root];
      node.extras ??= {};
      node.extras.moves ??= {};
      const next = json.scenes[0].nodes.find((index) => index > root) ?? nodes.length;
      for (const [name, window] of Object.entries(prop.moves)) {
        const clip = json.animations?.find((a) => a.name === name);
        const tracks = clip?.channels.filter((c) => c.target.node >= root && c.target.node < next) ?? [];
        if (group.length > 1 && !tracks.length) continue;
        const animatedScale = tracks.some((c) => c.target.node === root && c.target.path === 'scale');
        node.extras.moves[name] = { from: window[0], to: window[1], animatedScale };
      }
    }
  }
  const { glb } = await convertModel(game, id, model, meta, glbImages(model), null, emitters);
  const packed = gzipSync(glb, { level: 9 });
  const digest = sha256(packed);
  const entry = { file: `${game}/${id}.props.${digest.slice(0, 12)}.glb.gz`, size: packed.length, sha256: digest };
  return { entry, packed };
}

function resolveId(game, key, files) {
  const alias = ALIASES.filter((rule) => rule.key.test(key));
  if (alias.length === 0) {
    return key;
  }
  const names = (parseGLB(files.get('model.glb')).json.materials ?? []).map((m) => m.name);
  const match = alias.find((rule) => names.some((name) => rule.material.test(name)));
  if (!match) {
    throw new Error(`${game}/${key}: no alias matched materials ${names.join(', ')}`);
  }
  return match.id;
}

async function main() {
  const [rawDir, outDir, indexPath] = process.argv.slice(2);
  if (!rawDir || !outDir) {
    console.error('Usage: node scripts/import-character-original.mjs <raw-dir> <out-dir> [index.json]');
    process.exit(2);
  }
  const batches = (await readdir(rawDir)).filter((name) => name.endsWith('.bin.gz')).sort();
  const store = new TextureStore(outDir);
  const index = {};
  let total = 0;
  let propsTotal = 0;
  for (const batch of batches) {
    const characters = readBatch(await readFile(path.join(rawDir, batch)));
    for (const { game, key, files } of characters.values()) {
      const id = resolveId(game, key, files);
      const { glb, stats } = await convertCharacter(game, id, files, store);
      const packed = gzipSync(glb, { level: 9 });
      const digest = sha256(packed);
      const file = `${game}/${id}.${digest.slice(0, 12)}.glb.gz`;
      await mkdir(path.join(outDir, game), { recursive: true });
      await writeFile(path.join(outDir, file), packed);
      let props;
      if (files.has('props.glb')) {
        try {
          const meta = JSON.parse(new TextDecoder().decode(files.get('meta.json')));
          const converted = await convertProps(game, id, files.get('props.glb'), meta);
          if (converted) {
            props = converted.entry;
            await writeFile(path.join(outDir, props.file), converted.packed);
            propsTotal += props.size;
          }
        } catch (error) {
          throw new Error(`${game}/${key}: invalid props.glb: ${error.message}`);
        }
      }
      index[game] ??= {};
      if (index[game][id]) {
        throw new Error(`${game}/${id} appears twice`);
      }
      index[game][id] = { file, size: packed.length, sha256: digest, ...(props ? { props } : {}) };
      total += packed.length;
      console.log(
        `${game}/${id}: ${stats.vertices} vertices, ${stats.triangles} triangles, ${stats.targets} shape keys,` +
          ` ${(packed.length / 1e6).toFixed(2)} MB; ${stats.textures} textures ${(stats.textureBytes / 1e6).toFixed(2)} MB` +
          (props ? `; props ${(props.size / 1e6).toFixed(2)} MB` : ''),
      );
    }
  }
  await writeIndex(outDir, indexPath, index);
  const count = Object.values(index).reduce((n, rows) => n + Object.keys(rows).length, 0);
  console.log(
    `${count} characters, models ${(total / 1e6).toFixed(1)} MB, ` +
      `${store.written.size} textures ${(store.bytes / 1e6).toFixed(1)} MB, props ${(propsTotal / 1e6).toFixed(1)} MB`,
  );
}

if (process.argv[1] === import.meta.filename) await main();
