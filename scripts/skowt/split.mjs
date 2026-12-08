// Splits combined per-character capture streams into the importer batch format.
//
//   bun scripts/skowt/split.mjs
//
// Reads  work/incoming/<game>-<key>.bin.gz   (records prefixed motion/ or original/)
// Writes work/batches/motion/<game>-<key>.bin.gz    <game>/<key>/{model.glb,anim.glb,animMore.glb,meta.json}
//        work/batches/original/<game>-<key>.bin.gz  <game>/<key>/{model.glb,toon.glb,props.glb,meta.json}
//        work/raw-original/<game>/<key>/...         extracted original files (for merge-toon.mjs)

import { createReadStream, readdirSync } from 'node:fs';
import { createGunzip } from 'node:zlib';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { writeCaptureBatches } from '../split-capture.mjs';

const ROOT = fileURLToPath(new URL('.', import.meta.url));
const IN = path.join(ROOT, 'work', 'incoming');
const OUT = path.join(ROOT, 'work');

function readRecords(file) {
  return new Promise((resolve, reject) => {
    let buf = Buffer.alloc(0);
    const records = [];
    const rs = createReadStream(file).pipe(createGunzip());
    rs.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk]);
      for (;;) {
        if (buf.length < 8) break;
        const nameLen = buf.readUInt32LE(0);
        const dataLen = buf.readUInt32LE(4);
        if (buf.length < 8 + nameLen + dataLen) break;
        const name = buf.subarray(8, 8 + nameLen).toString('utf8');
        const data = Buffer.from(buf.subarray(8 + nameLen, 8 + nameLen + dataLen));
        records.push({ name, data });
        buf = buf.subarray(8 + nameLen + dataLen);
      }
    });
    rs.on('end', () => resolve(records));
    rs.on('error', reject);
  });
}

for (const file of readdirSync(IN).filter((f) => f.endsWith('.bin.gz')).sort()) {
  const records = await readRecords(path.join(IN, file));
  console.log(file, writeCaptureBatches(OUT, file, records).join(','));
}
