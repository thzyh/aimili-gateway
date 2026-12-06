import { expect, it } from 'vitest'
import { encodeQrMatrix, qrToSvgPath } from './qrcode'

it('encodes typical VLESS REALITY and SOCKS5H URIs into valid local SVG QR matrices', () => {
  const samples = [
    'socks5h://user:pass@example.com:30000',
    'vless://11111111-2222-3333-4444-555555555555@example.com:8443?type=tcp&security=reality&pbk=AbCdEfGhIjKlMnOpQrStUvWxYz0123456789ABCDEFG&fp=chrome&sni=www.microsoft.com&sid=a1b2c3d4&flow=xtls-rprx-vision#%E4%B8%BB%E8%BF%9E%E6%8E%A5',
  ]
  for (const uri of samples) {
    const matrix = encodeQrMatrix(uri)
    expect(matrix.size).toBeGreaterThanOrEqual(21)
    expect(matrix.modules.length).toBe(matrix.size * matrix.size)
    // Verify top-left finder pattern corner is dark
    expect(matrix.modules[0]).toBe(1)
    const svg = qrToSvgPath(matrix)
    expect(svg.viewBox).toBe(`0 0 ${matrix.size + 8} ${matrix.size + 8}`)
    expect(svg.path.length).toBeGreaterThan(100)
  }
})

it('rejects excessively large payloads cleanly instead of overflowing', () => {
  expect(() => encodeQrMatrix('x'.repeat(2000))).toThrow('qr_payload_too_large')
})
