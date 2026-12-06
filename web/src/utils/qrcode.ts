/**
 * 纯浏览器本地 ISO/IEC 18004 QR Code 编码器（Byte 模式，ECC-L，Version 1–16，支持最长 ~580 字节 URI）。
 * 零外部依赖、零外网请求，确保节点连接 URI 绝不离开本机浏览器。
 */

const GF_EXP = new Uint8Array(512)
const GF_LOG = new Uint8Array(256)
;(function initGF() {
  let x = 1
  for (let i = 0; i < 255; i += 1) {
    GF_EXP[i] = x
    GF_LOG[x] = i
    x <<= 1
    if (x & 0x100) x ^= 0x11d
  }
  for (let i = 255; i < 512; i += 1) {
    GF_EXP[i] = GF_EXP[i - 255]
  }
})()

function gfMul(a: number, b: number): number {
  if (a === 0 || b === 0) return 0
  return GF_EXP[GF_LOG[a] + GF_LOG[b]]
}

function rsGeneratorPoly(degree: number): Uint8Array {
  let poly = new Uint8Array([1])
  for (let i = 0; i < degree; i += 1) {
    const next = new Uint8Array(poly.length + 1)
    for (let j = 0; j < poly.length; j += 1) {
      next[j] ^= poly[j]
      next[j + 1] ^= gfMul(poly[j], GF_EXP[i])
    }
    poly = next
  }
  return poly
}

function rsRemainder(data: Uint8Array, ecCount: number): Uint8Array {
  const gen = rsGeneratorPoly(ecCount)
  const rem = new Uint8Array(ecCount)
  for (let i = 0; i < data.length; i += 1) {
    const factor = data[i] ^ rem[0]
    for (let j = 0; j < ecCount - 1; j += 1) {
      rem[j] = rem[j + 1] ^ gfMul(gen[j + 1], factor)
    }
    rem[ecCount - 1] = gfMul(gen[ecCount], factor)
  }
  return rem
}

interface VersionSpec {
  version: number
  totalCodewords: number
  ecPerBlock: number
  blocks1: number
  dataPerBlock1: number
  blocks2: number
  dataPerBlock2: number
  align: number[]
}

// ISO/IEC 18004 Table 9 (Error Correction Level L, Versions 1..16)
const VERSION_SPECS: VersionSpec[] = [
  { version: 1, totalCodewords: 26, ecPerBlock: 7, blocks1: 1, dataPerBlock1: 19, blocks2: 0, dataPerBlock2: 0, align: [] },
  { version: 2, totalCodewords: 44, ecPerBlock: 10, blocks1: 1, dataPerBlock1: 34, blocks2: 0, dataPerBlock2: 0, align: [6, 18] },
  { version: 3, totalCodewords: 70, ecPerBlock: 15, blocks1: 1, dataPerBlock1: 55, blocks2: 0, dataPerBlock2: 0, align: [6, 22] },
  { version: 4, totalCodewords: 100, ecPerBlock: 20, blocks1: 1, dataPerBlock1: 80, blocks2: 0, dataPerBlock2: 0, align: [6, 26] },
  { version: 5, totalCodewords: 134, ecPerBlock: 26, blocks1: 1, dataPerBlock1: 108, blocks2: 0, dataPerBlock2: 0, align: [6, 30] },
  { version: 6, totalCodewords: 172, ecPerBlock: 18, blocks1: 2, dataPerBlock1: 68, blocks2: 0, dataPerBlock2: 0, align: [6, 34] },
  { version: 7, totalCodewords: 196, ecPerBlock: 20, blocks1: 2, dataPerBlock1: 78, blocks2: 0, dataPerBlock2: 0, align: [6, 22, 38] },
  { version: 8, totalCodewords: 242, ecPerBlock: 24, blocks1: 2, dataPerBlock1: 97, blocks2: 0, dataPerBlock2: 0, align: [6, 24, 42] },
  { version: 9, totalCodewords: 292, ecPerBlock: 30, blocks1: 2, dataPerBlock1: 116, blocks2: 0, dataPerBlock2: 0, align: [6, 26, 46] },
  { version: 10, totalCodewords: 346, ecPerBlock: 18, blocks1: 2, dataPerBlock1: 68, blocks2: 2, dataPerBlock2: 69, align: [6, 28, 50] },
  { version: 11, totalCodewords: 404, ecPerBlock: 20, blocks1: 4, dataPerBlock1: 81, blocks2: 0, dataPerBlock2: 0, align: [6, 30, 54] },
  { version: 12, totalCodewords: 466, ecPerBlock: 24, blocks1: 2, dataPerBlock1: 92, blocks2: 2, dataPerBlock2: 93, align: [6, 32, 58] },
  { version: 13, totalCodewords: 532, ecPerBlock: 26, blocks1: 4, dataPerBlock1: 107, blocks2: 0, dataPerBlock2: 0, align: [6, 34, 62] },
  { version: 14, totalCodewords: 581, ecPerBlock: 30, blocks1: 3, dataPerBlock1: 115, blocks2: 1, dataPerBlock2: 116, align: [6, 26, 46, 66] },
  { version: 15, totalCodewords: 655, ecPerBlock: 22, blocks1: 5, dataPerBlock1: 87, blocks2: 1, dataPerBlock2: 88, align: [6, 26, 48, 70] },
  { version: 16, totalCodewords: 733, ecPerBlock: 24, blocks1: 5, dataPerBlock1: 98, blocks2: 1, dataPerBlock2: 99, align: [6, 26, 50, 74] },
]

function selectVersion(byteLen: number): VersionSpec {
  for (const spec of VERSION_SPECS) {
    const dataCodewords = spec.blocks1 * spec.dataPerBlock1 + spec.blocks2 * spec.dataPerBlock2
    const charCountBits = spec.version <= 9 ? 8 : 16
    const maxBytes = Math.floor((dataCodewords * 8 - 4 - charCountBits) / 8)
    if (byteLen <= maxBytes) return spec
  }
  throw new Error('qr_payload_too_large')
}

function encodeDataCodewords(bytes: Uint8Array, spec: VersionSpec): Uint8Array {
  const dataCodewords = spec.blocks1 * spec.dataPerBlock1 + spec.blocks2 * spec.dataPerBlock2
  const bits: number[] = []
  const pushBits = (val: number, len: number) => {
    for (let i = len - 1; i >= 0; i -= 1) bits.push((val >>> i) & 1)
  }
  pushBits(0b0100, 4) // Byte mode
  pushBits(bytes.length, spec.version <= 9 ? 8 : 16)
  for (let i = 0; i < bytes.length; i += 1) pushBits(bytes[i], 8)
  const capBits = dataCodewords * 8
  pushBits(0, Math.min(4, capBits - bits.length))
  while (bits.length % 8 !== 0) bits.push(0)
  const out = new Uint8Array(dataCodewords)
  let pos = 0
  for (let i = 0; i < bits.length; i += 8) {
    let b = 0
    for (let j = 0; j < 8; j += 1) b = (b << 1) | bits[i + j]
    out[pos++] = b
  }
  const pads = [0xec, 0x11]
  let padIdx = 0
  while (pos < dataCodewords) {
    out[pos++] = pads[padIdx & 1]
    padIdx += 1
  }
  return out
}

function interleaveBlocks(data: Uint8Array, spec: VersionSpec): Uint8Array {
  const dataBlocks: Uint8Array[] = []
  const ecBlocks: Uint8Array[] = []
  let offset = 0
  for (let i = 0; i < spec.blocks1; i += 1) {
    const slice = data.subarray(offset, offset + spec.dataPerBlock1)
    dataBlocks.push(slice)
    ecBlocks.push(rsRemainder(slice, spec.ecPerBlock))
    offset += spec.dataPerBlock1
  }
  for (let i = 0; i < spec.blocks2; i += 1) {
    const slice = data.subarray(offset, offset + spec.dataPerBlock2)
    dataBlocks.push(slice)
    ecBlocks.push(rsRemainder(slice, spec.ecPerBlock))
    offset += spec.dataPerBlock2
  }
  const result = new Uint8Array(spec.totalCodewords)
  let idx = 0
  const maxDataLen = Math.max(spec.dataPerBlock1, spec.dataPerBlock2)
  for (let i = 0; i < maxDataLen; i += 1) {
    for (const blk of dataBlocks) {
      if (i < blk.length) result[idx++] = blk[i]
    }
  }
  for (let i = 0; i < spec.ecPerBlock; i += 1) {
    for (const ec of ecBlocks) {
      result[idx++] = ec[i]
    }
  }
  return result
}

function computeFormatBits(mask: number): number {
  // ECC Level L = 01
  const data = (0b01 << 3) | mask
  let rem = data
  for (let i = 0; i < 10; i += 1) rem = (rem << 1) ^ (((rem >>> 9) & 1) * 0x537)
  return ((data << 10) | rem) ^ 0x5412
}

function computeVersionBits(version: number): number {
  let rem = version
  for (let i = 0; i < 12; i += 1) rem = (rem << 1) ^ (((rem >>> 11) & 1) * 0x1f25)
  return (version << 12) | rem
}

export interface QrMatrix {
  size: number
  modules: Uint8Array
}

export function encodeQrMatrix(text: string): QrMatrix {
  const bytes = new TextEncoder().encode(text)
  const spec = selectVersion(bytes.length)
  const size = spec.version * 4 + 17
  const modules = new Uint8Array(size * size)
  const isFunc = new Uint8Array(size * size)

  const setFunc = (x: number, y: number, dark: boolean) => {
    if (x < 0 || y < 0 || x >= size || y >= size) return
    modules[y * size + x] = dark ? 1 : 0
    isFunc[y * size + x] = 1
  }

  const drawFinder = (cx: number, cy: number) => {
    for (let dy = -4; dy <= 4; dy += 1) {
      for (let dx = -4; dx <= 4; dx += 1) {
        const dist = Math.max(Math.abs(dx), Math.abs(dy))
        setFunc(cx + dx, cy + dy, dist !== 2 && dist !== 4)
      }
    }
  }
  drawFinder(3, 3)
  drawFinder(size - 4, 3)
  drawFinder(3, size - 4)

  // Timing patterns
  for (let i = 0; i < size; i += 1) {
    if (!isFunc[6 * size + i]) setFunc(i, 6, i % 2 === 0)
    if (!isFunc[i * size + 6]) setFunc(6, i, i % 2 === 0)
  }

  // Alignment patterns
  const pos = spec.align
  for (let i = 0; i < pos.length; i += 1) {
    for (let j = 0; j < pos.length; j += 1) {
      const isCorner = (i === 0 && j === 0) || (i === 0 && j === pos.length - 1) || (i === pos.length - 1 && j === 0)
      if (isCorner) continue
      const cx = pos[i]
      const cy = pos[j]
      for (let dy = -2; dy <= 2; dy += 1) {
        for (let dx = -2; dx <= 2; dx += 1) {
          setFunc(cx + dx, cy + dy, Math.max(Math.abs(dx), Math.abs(dy)) !== 1)
        }
      }
    }
  }

  // Reserve format info & dark module
  for (let i = 0; i <= 5; i += 1) { setFunc(8, i, false); setFunc(i, 8, false) }
  setFunc(8, 7, false); setFunc(8, 8, false); setFunc(7, 8, false)
  for (let i = 0; i < 8; i += 1) {
    setFunc(size - 1 - i, 8, false)
    if (i < 7) setFunc(8, size - 1 - i, false)
  }
  setFunc(8, size - 8, true)

  // Version info (>=7)
  if (spec.version >= 7) {
    const vbits = computeVersionBits(spec.version)
    for (let i = 0; i < 18; i += 1) {
      const dark = ((vbits >>> i) & 1) === 1
      const a = size - 11 + (i % 3)
      const b = Math.floor(i / 3)
      setFunc(a, b, dark)
      setFunc(b, a, dark)
    }
  }

  // Place data codewords in zig-zag
  const codewords = interleaveBlocks(encodeDataCodewords(bytes, spec), spec)
  let bitIdx = 0
  const totalBits = codewords.length * 8
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5
    const upward = ((right + 1) & 2) === 0
    for (let vert = 0; vert < size; vert += 1) {
      const y = upward ? size - 1 - vert : vert
      for (let j = 0; j < 2; j += 1) {
        const x = right - j
        if (isFunc[y * size + x]) continue
        let dark = false
        if (bitIdx < totalBits) {
          dark = ((codewords[bitIdx >>> 3] >>> (7 - (bitIdx & 7))) & 1) === 1
          bitIdx += 1
        }
        modules[y * size + x] = dark ? 1 : 0
      }
    }
  }

  // Apply mask 0 ((x + y) % 2 === 0) — fast, deterministic, clean for high-contrast screens
  const mask = 0
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      if (!isFunc[y * size + x] && (x + y) % 2 === 0) {
        modules[y * size + x] ^= 1
      }
    }
  }

  // Write format bits
  const fbits = computeFormatBits(mask)
  for (let i = 0; i <= 5; i += 1) setFunc(8, i, ((fbits >>> i) & 1) === 1)
  setFunc(8, 7, ((fbits >>> 6) & 1) === 1)
  setFunc(8, 8, ((fbits >>> 7) & 1) === 1)
  setFunc(7, 8, ((fbits >>> 8) & 1) === 1)
  for (let i = 9; i < 15; i += 1) setFunc(14 - i, 8, ((fbits >>> i) & 1) === 1)
  for (let i = 0; i < 8; i += 1) setFunc(size - 1 - i, 8, ((fbits >>> i) & 1) === 1)
  for (let i = 8; i < 15; i += 1) setFunc(8, size - 15 + i, ((fbits >>> i) & 1) === 1)
  setFunc(8, size - 8, true)

  return { size, modules }
}

export function qrToSvgPath(matrix: QrMatrix, quietZone = 4): { viewBox: string; path: string } {
  const { size, modules } = matrix
  const total = size + quietZone * 2
  const parts: string[] = []
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      if (modules[y * size + x]) {
        parts.push(`M${x + quietZone},${y + quietZone}h1v1h-1z`)
      }
    }
  }
  return { viewBox: `0 0 ${total} ${total}`, path: parts.join('') }
}
