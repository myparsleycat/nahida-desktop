// Bake each emitter in clip time so seeking, looping and archived wallpapers need no simulation history.
const mix = (a, b, t) => a + (b - a) * t;
const white = [1, 1, 1, 1];

function sample(keys, t, channel = 1, cubic = false) {
  if (!keys?.length) return 1;
  const i = keys.findIndex((key) => key[0] >= t);
  if (i < 0) return keys.at(-1)[channel];
  if (!i) return keys[0][channel];
  const a = keys[i - 1], b = keys[i];
  const dt = b[0] - a[0], u = (t - a[0]) / dt;
  if (!cubic) return mix(a[channel], b[channel], u);
  return mix(a[1], b[1], u * u * (3 - 2 * u)) + dt * u * (1 - u) * ((1 - u) * a[3] - u * b[2]);
}

function value(curve, t, random, fallback = 0) {
  if (!curve) return fallback;
  const { m, s, lo, c, c0 } = curve;
  if (m === 3) return mix(lo, s, random);
  if (m === 0) return s;
  const high = sample(c, t, 1, true);
  return s * (m === 2 ? mix(sample(c0, t, 1, true), high, random) : high);
}

function color(source, t, random) {
  if (!source) return white;
  const gradient = (g, at = t) => [sample(g.c, at), sample(g.c, at, 2), sample(g.c, at, 3), sample(g.a, at)];
  const { m, c, c0, g, g0 } = source;
  if (m === 0) return c;
  if (m === 4) return gradient(g, random);
  const high = m === 2 ? c : gradient(g);
  if (m === 1) return high;
  const low = m === 2 ? c0 : gradient(g0);
  return high.map((v, i) => mix(low[i], v, random));
}

function spawn(shape, random) {
  const pos = [0, 0, 0], dir = [0, 0, 1];
  if (!shape) return { pos, dir };
  const angle = random() * (shape.arc?.value ?? 360) * Math.PI / 180;
  const x = Math.cos(angle), y = Math.sin(angle);
  const radius = shape.radius?.value ?? 0;
  const r = radius * (1 - (shape.radiusThickness ?? 1) * (1 - Math.cbrt(random())));
  if ([0, 1, 2, 3].includes(shape.type)) {
    const z = shape.type < 2 ? 2 * random() - 1 : random();
    const xy = Math.sqrt(1 - z * z);
    dir[0] = x * xy;
    dir[1] = y * xy;
    dir[2] = z;
    for (let i = 0; i < 3; i++) pos[i] = dir[i] * r;
  } else if ([4, 7, 8, 9, 10, 12, 13].includes(shape.type)) {
    const tilt = shape.type >= 10 ? Math.PI / 2 : shape.angle * Math.PI / 180;
    const z = [8, 9].includes(shape.type) ? random() * shape.length : 0;
    const width = r + z * Math.tan(tilt);
    pos[0] = x * width;
    pos[1] = y * width;
    pos[2] = z;
    dir[0] = x * Math.sin(tilt);
    dir[1] = y * Math.sin(tilt);
    dir[2] = Math.cos(tilt);
  } else if ([5, 15, 16, 17].includes(shape.type)) {
    for (let i = 0; i < (shape.type === 17 ? 2 : 3); i++) pos[i] = random() - 0.5;
  }
  for (let i = 0; i < 3; i++) pos[i] *= shape.m_Scale[i];
  for (const axis of [2, 0, 1]) {
    const a = shape.m_Rotation[axis] * Math.PI / 180;
    const i = (axis + 1) % 3, j = (axis + 2) % 3;
    for (const v of [pos, dir]) {
      [v[i], v[j]] = [v[i] * Math.cos(a) - v[j] * Math.sin(a), v[i] * Math.sin(a) + v[j] * Math.cos(a)];
    }
  }
  for (let i = 0; i < 3; i++) pos[i] += shape.m_Position[i];
  return { pos, dir };
}

function particleSamples(out, p, birth, phase, random) {
  const { start, modules = {}, renderer } = p;
  const speed = p.speed ?? 1;
  const initial = (curve, fallback) => value(curve, phase, random(), fallback);
  const life = initial(start.startLifetime);
  if (!(life > 0)) return 0;
  const { pos, dir } = spawn(p.shape, random);
  const velocity = initial(start.startSpeed), gravity = initial(start.gravityModifier) * 9.81;
  const size = initial(start.startSize, 1);
  const sy = start.size3D ? initial(start.startSizeY) : size;
  const sz = start.size3D ? initial(start.startSizeZ) : size;
  const tint = color(start.startColor, phase, random());
  let rotation = initial(start.startRotation);
  const cr = random(), sr = random(), rr = random(), vr = random();
  const uv = modules.uv, cols = uv?.tilesX || 1, rows = uv?.tilesY || 1;
  const first = initial(uv?.startFrame), row = uv?.randomRow ? Math.floor(random() * rows) : uv?.rowIndex;
  const steps = Math.min(48, Math.max(4, Math.ceil(life * 20)));
  const dt = life / steps;
  // Version 1 compares expiry times at the precision of the stored keys.
  out.push(birth, birth + life / speed, steps + 1, 1);
  for (let n = 0; n <= steps; n++) {
    const t = n / steps;
    const scale = value(modules.size?.curve, t, sr, 1);
    let height = sy * (modules.size?.separateAxes ? value(modules.size.y, t, sr) : scale);
    const depth = sz * (modules.size?.separateAxes ? value(modules.size.z, t, sr) : scale);
    const rgba = color(modules.color?.gradient, t, cr);
    const v = modules.velocity;
    const mid = Math.max(0, (n - 0.5) / steps);
    const move = [v?.x, v?.y, v?.z].map((curve, i) =>
      (dir[i] * velocity + value(curve, mid, vr) - (i === 1 ? gravity * mid * life : 0)) *
      value(v?.speedModifier, mid, vr, 1));
    const limit = modules.limit;
    if (limit && !limit.separateAxis) {
      const magnitude = Math.hypot(...move);
      const maximum = value(limit.magnitude, mid, vr);
      if (magnitude > maximum) {
        const damp = Math.pow(1 - limit.dampen, mid * life * 60);
        const factor = mix(maximum, magnitude, damp) / magnitude;
        for (let i = 0; i < 3; i++) move[i] *= factor;
      }
    }
    if (n) {
      for (let i = 0; i < 3; i++) pos[i] += dt * move[i];
      rotation += dt * value(modules.rotation?.curve, mid, rr);
    }
    if (renderer.mode === 1) {
      height = height * Math.abs(renderer.lengthScale || 1) + Math.hypot(...move) * renderer.velocityScale;
    }
    const tiles = uv?.animationType === 1 ? cols : cols * rows;
    const frame = Math.floor((first + value(uv?.frameOverTime, t, sr) * (uv?.cycles ?? 1)) * tiles) % tiles;
    const y = uv?.animationType === 1 ? row : Math.floor(frame / cols);
    out.push(-pos[0], pos[1], pos[2], renderer.mode === 1 ? Math.atan2(move[0], move[1]) : rotation,
      size * scale, height, depth, renderer.mode === 4 ? 0 : 1,
      ...tint.map((c, i) => c * rgba[i]), 1 / cols, 1 / rows, (frame % cols) / cols, y / rows);
  }
  return birth + life / speed;
}

function halfTurn(angle) {
  return angle?.m === 0 && Math.abs(Math.abs(angle.s) - Math.PI) < 1e-5;
}

export function emitterSettings(p, name, meshCount) {
  const { renderer, start, emission } = p;
  const settings = {};
  if (renderer.mode === 0 && renderer.align === 2) settings.local = true;
  if (renderer.mode === 4 && start.rotation3D) {
    if (halfTurn(start.startRotationX)) settings.halfTurnX = true;
    if (halfTurn(start.startRotationY)) settings.halfTurnY = true;
  }
  const plays = p.plays[name];
  const rate = emission?.rate;
  if (p.loop && plays.length === 1 && plays[0][1] == null && rate?.s > 0) {
    const life = start.startLifetime;
    if (meshCount === 1 && start.maxNumParticles === 1 && rate.m === 0 && life?.m === 0 && rate.s * life.s >= 1) {
      // Emission is sampled at 60 Hz, even when the requested rate is higher.
      settings.replacement = Math.ceil(60 / rate.s) / (60 * (p.speed ?? 1));
    }
    if (settings.replacement || start.maxNumParticles > 1 || !emission.bursts?.length) {
      settings.continuous = true;
      if (!settings.replacement) settings.maxParticles = start.maxNumParticles ?? 1;
      if (plays[0][0] > 0) settings.start = plays[0][0];
    }
  }
  return settings;
}

export function bakeEmitter(p, moves, writer, meshCount = 1) {
  const clips = Array.from({ length: meshCount }, () => ({}));
  if (p.renderer?.enabled === false || p.renderer?.mode === 5 || p.speed === 0) return clips;
  const speed = p.speed ?? 1;
  const duration = p.duration || 1;
  let seed = p.seed || 1;
  const random = () => ((seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0) / 4294967296);
  for (const [name, plays] of Object.entries(p.plays)) {
    const window = moves[name];
    if (!window) continue;
    const samples = clips.map(() => []);
    for (const [start, stop] of plays) {
      const from = start + value(p.delay, 0, random()) / speed;
      const end = Math.min(stop ?? Infinity, window.to);
      const events = [];
      const rateRandom = random();
      let emitted = 0;
      for (let cycle = from; cycle < end; cycle += duration / speed) {
        for (const [offset, count, repeat, interval] of p.emission?.bursts ?? []) {
          for (let j = 0; j < (repeat || 1); j++) {
            const time = offset + j * interval;
            if (time >= duration || cycle + time / speed >= end) break;
            events.push([cycle + time / speed, time / duration, Math.round(value(count, 0, random()))]);
          }
        }
        const span = Math.min(duration, (end - cycle) * speed);
        for (let t = 0; t < span; t += 1 / 60) {
          emitted += value(p.emission?.rate, t / duration, rateRandom) * Math.min(1 / 60, span - t);
          const count = Math.floor(emitted + 1e-9);
          if (count > 0) {
            events.push([cycle + t / speed, t / duration, count]);
            emitted -= count;
          }
        }
        if (!p.loop) break;
      }
      let alive = [];
      for (const [birth, phase, count] of events.sort((a, b) => a[0] - b[0])) {
        // Compare at the precision of the GLB accessor so an expiring particle frees its slot on this tick.
        alive = alive.filter((death) => Math.fround(death) > Math.fround(birth));
        for (let i = 0; i < count && alive.length < (p.start.maxNumParticles ?? 1); i++) {
          const mesh = meshCount === 1 ? 0 : Math.floor(random() * meshCount);
          alive.push(particleSamples(samples[mesh], p, birth, phase, random));
        }
      }
    }
    for (const [index, values] of samples.entries()) {
      if (!values.every(Number.isFinite)) throw new Error('invalid particle samples for ' + name);
      if (values.length) clips[index][name] = writer.floats(values, 'VEC4', false);
    }
  }
  return clips;
}
