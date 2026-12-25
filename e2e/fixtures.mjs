// Makes the files the test uploads. Nothing binary is kept in the repository.
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { randomBytes } from 'node:crypto';
import fs from 'node:fs/promises';
import path from 'node:path';

const exec = promisify(execFile);
const big = { maxBuffer: 64 << 20 };

export async function makeFixtures(dir) {
  await fs.mkdir(dir, { recursive: true });
  const p = (name) => path.join(dir, name);
  const files = {
    jpg: p('photo.jpg'),
    png: p('picture.png'),
    webp: p('web.webp'),
    mp4: p('film.mp4'),
    pdf: p('paper.pdf'),
    large: p('large.png'),
    flat: p('flat.png'),
    broken: p('broken.mp4'),
    text: p('notes.txt'),
    logo: p('logo.png'),
  };
  const convert = (...args) => exec('convert', args, big);

  await Promise.all([
    // Fractal clouds with grain stand in for a photo: smooth areas and texture.
    convert('-size', '1200x900', '-seed', '42', 'plasma:fractal', '-attenuate', '0.15',
      '+noise', 'Gaussian', '-quality', '92', files.jpg),
    convert('-size', '1000x760', '-seed', '7', 'plasma:tomato-steelblue', files.png),
    convert('-size', '1100x800', '-seed', '11', 'plasma:fractal', '-attenuate', '0.15',
      '+noise', 'Gaussian', p('web.ppm'))
      .then(() => exec('ffmpeg', ['-v', 'error', '-i', p('web.ppm'), '-c:v', 'libwebp', '-quality', '92', files.webp])),
    exec('ffmpeg', ['-v', 'error', '-f', 'lavfi', '-i', 'testsrc2=s=640x360:r=25:d=2.5',
      '-f', 'lavfi', '-i', 'sine=frequency=440:duration=2.5', '-c:v', 'libx264', '-preset', 'veryfast',
      '-pix_fmt', 'yuv420p', '-c:a', 'aac', '-shortest', files.mp4]),
    convert('-size', '200x60', 'xc:#cc3344', files.logo),
    convert('-size', '800x600', 'xc:rgb(90,90,90)', files.flat),
    // Random pixels do not compress, so this is about 12 MB: three upload chunks.
    fs.writeFile(p('large.raw'), randomBytes(2400 * 1700 * 3))
      .then(() => convert('-size', '2400x1700', '-depth', '8', `rgb:${p('large.raw')}`, files.large)),
    fs.writeFile(files.pdf, makePDF(['First page of the paper', 'Second page of the paper'])),
    fs.writeFile(files.broken, Buffer.concat([
      Buffer.from('0000001c667479706d703432000000006d70343269736f6d61766331', 'hex'), randomBytes(50000)])),
    fs.writeFile(files.text, 'This is not a picture, a film or a PDF.\n'),
  ]);
  return files;
}

function makePDF(pages) {
  const objects = [
    '<< /Type /Catalog /Pages 2 0 R >>',
    `<< /Type /Pages /Count ${pages.length} /Kids [${pages.map((_, i) => `${4 + i * 2} 0 R`).join(' ')}] >>`,
    '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>',
  ];
  pages.forEach((text, i) => {
    const stream = `BT /F1 24 Tf 72 720 Td (${text}) Tj ET`;
    objects.push(`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents ${5 + i * 2} 0 R `
      + '/Resources << /Font << /F1 3 0 R >> >> >>');
    objects.push(`<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`);
  });
  let out = '%PDF-1.4\n';
  const offsets = objects.map((body, i) => {
    const at = out.length;
    out += `${i + 1} 0 obj\n${body}\nendobj\n`;
    return at;
  });
  const xref = out.length;
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`;
  out += offsets.map((o) => `${String(o).padStart(10, '0')} 00000 n \n`).join('');
  out += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return out;
}

// --- Checks on delivered files ---

export async function checkVideo(file) {
  const { stdout } = await exec('ffprobe', ['-v', 'error', '-show_streams', '-show_format', '-of', 'json', file], big);
  const info = JSON.parse(stdout);
  const video = info.streams.find((s) => s.codec_type === 'video');
  if (!video) throw new Error('delivered film has no picture');
  if (!info.streams.some((s) => s.codec_type === 'audio')) throw new Error('delivered film lost its sound');
  if (video.width !== 640 || video.height !== 360) throw new Error(`delivered film is ${video.width}x${video.height}`);
  const secs = Number(info.format.duration);
  if (!(secs > 2 && secs < 3.2)) throw new Error(`delivered film lasts ${secs} s, not 2.5 s`);
  // Decode every frame; -xerror turns the first damaged one into a failure.
  await exec('ffmpeg', ['-v', 'error', '-xerror', '-i', file, '-f', 'null', '-'], big);
}

export async function checkImage(file, format, width, height) {
  const { stdout } = await exec('identify', ['-format', '%m %w %h', file], big);
  if (stdout.trim() !== `${format} ${width} ${height}`) {
    throw new Error(`${path.basename(file)} is "${stdout.trim()}", expected "${format} ${width} ${height}"`);
  }
  await exec('convert', ['-regard-warnings', file, 'null:'], big);
}

export async function checkPDF(file, pages) {
  const { stdout, stderr } = await exec('pdfinfo', [file], big);
  if (stderr.trim()) throw new Error(`pdfinfo complains: ${stderr.trim()}`);
  const n = Number(/^Pages:\s+(\d+)/m.exec(stdout)?.[1]);
  if (n !== pages) throw new Error(`delivered PDF has ${n} pages, expected ${pages}`);
  const text = (await exec('pdftotext', [file, '-'], big)).stdout;
  if (!text.includes('First page of the paper')) throw new Error('delivered PDF lost its text');
}

export async function renderPDF(file) {
  return (await exec('pdftoppm', ['-r', '60', '-f', '1', '-l', '1', file],
    { ...big, encoding: 'buffer' })).stdout;
}

// Largest difference in brightness from 90 (the flat test picture), 0-255.
export async function flatDeviation(file) {
  const { stdout } = await exec('convert', [file, '-depth', '8', 'gray:-'], { ...big, encoding: 'buffer' });
  let max = 0;
  for (const v of stdout) max = Math.max(max, Math.abs(v - 90));
  return max;
}

export async function unzip(file, dir) {
  await exec('unzip', ['-q', '-o', file, '-d', dir], big);
  return (await fs.readdir(dir)).sort();
}
