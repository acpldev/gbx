#!/usr/bin/env python3
"""Zero-dependency visual UI element / object box detector for mobile & desktop screenshots.

Fallback for environments where Google's `android screen capture --annotate` is unavailable
(e.g., iOS, desktop screenshots, or machines without Android CLI installed). Uses only the
Python 3 standard library (no Pillow / OpenCV / NumPy required).

Usage:
    python3 detect_ui_boxes.py input.png [--annotate out.png] [--max-boxes 40]
        [--edge-thresh 45] [--min-area 120] [--min-round 0.0]
"""

import argparse
import collections
import json
import math
import struct
import sys
import zlib


def _paeth(a: int, b: int, c: int) -> int:
    p = a + b - c
    pa = abs(p - a)
    pb = abs(p - b)
    pc = abs(p - c)
    if pa <= pb and pa <= pc:
        return a
    if pb <= pc:
        return b
    return c


def decode_png(path: str):
    """Decode an 8-bit non-interlaced PNG into (width, height, rgb_bytes)."""
    with open(path, "rb") as f:
        data = f.read()
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        raise ValueError("not a PNG file")

    pos = 8
    width = height = bit_depth = color_type = interlace = 0
    palette = None
    idat = bytearray()

    while pos + 8 <= len(data):
        length, ctype = struct.unpack(">I4s", data[pos : pos + 8])
        pos += 8
        chunk = data[pos : pos + length]
        pos += length + 4  # skip CRC
        if ctype == b"IHDR":
            width, height, bit_depth, color_type, _, _, interlace = struct.unpack(
                ">IIBBBBB", chunk
            )
        elif ctype == b"PLTE":
            palette = chunk
        elif ctype == b"IDAT":
            idat.extend(chunk)
        elif ctype == b"IEND":
            break

    if width <= 0 or height <= 0:
        raise ValueError("invalid PNG dimensions")
    if bit_depth != 8 or interlace != 0:
        raise ValueError(f"unsupported PNG format (bit_depth={bit_depth}, interlace={interlace})")

    channels = {0: 1, 2: 3, 3: 1, 4: 2, 6: 4}.get(color_type)
    if channels is None:
        raise ValueError(f"unsupported PNG color_type={color_type}")

    raw = zlib.decompress(bytes(idat))
    bpp = channels
    stride = width * bpp
    expected = height * (stride + 1)
    if len(raw) < expected:
        raise ValueError("truncated PNG image data")

    prev = bytearray(stride)
    rgb = bytearray(width * height * 3)
    in_pos = 0

    for y in range(height):
        flt = raw[in_pos]
        in_pos += 1
        row = bytearray(raw[in_pos : in_pos + stride])
        in_pos += stride

        if flt == 1:  # Sub
            for i in range(bpp, stride):
                row[i] = (row[i] + row[i - bpp]) & 0xFF
        elif flt == 2:  # Up
            for i in range(stride):
                row[i] = (row[i] + prev[i]) & 0xFF
        elif flt == 3:  # Average
            for i in range(stride):
                left = row[i - bpp] if i >= bpp else 0
                row[i] = (row[i] + ((left + prev[i]) >> 1)) & 0xFF
        elif flt == 4:  # Paeth
            for i in range(stride):
                left = row[i - bpp] if i >= bpp else 0
                up = prev[i]
                up_left = prev[i - bpp] if i >= bpp else 0
                row[i] = (row[i] + _paeth(left, up, up_left)) & 0xFF
        elif flt != 0:
            raise ValueError(f"unsupported PNG filter {flt}")

        out_off = y * width * 3
        if color_type == 2:  # RGB
            rgb[out_off : out_off + width * 3] = row
        elif color_type == 6:  # RGBA
            for x in range(width):
                si = x * 4
                di = out_off + x * 3
                rgb[di] = row[si]
                rgb[di + 1] = row[si + 1]
                rgb[di + 2] = row[si + 2]
        elif color_type == 0:  # Gray
            for x in range(width):
                v = row[x]
                di = out_off + x * 3
                rgb[di] = rgb[di + 1] = rgb[di + 2] = v
        elif color_type == 4:  # Gray+Alpha
            for x in range(width):
                v = row[x * 2]
                di = out_off + x * 3
                rgb[di] = rgb[di + 1] = rgb[di + 2] = v
        elif color_type == 3:  # Indexed
            if palette is None:
                raise ValueError("indexed PNG missing PLTE chunk")
            for x in range(width):
                idx = row[x] * 3
                di = out_off + x * 3
                rgb[di] = palette[idx]
                rgb[di + 1] = palette[idx + 1]
                rgb[di + 2] = palette[idx + 2]
        prev = row

    return width, height, rgb


def encode_png_rgb(path: str, width: int, height: int, rgb: bytearray):
    """Write an 8-bit RGB PNG using only Python stdlib."""
    def make_chunk(ctype: bytes, payload: bytes) -> bytes:
        crc = zlib.crc32(ctype)
        crc = zlib.crc32(payload, crc) & 0xFFFFFFFF
        return struct.pack(">I", len(payload)) + ctype + payload + struct.pack(">I", crc)

    raw = bytearray()
    row_len = width * 3
    for y in range(height):
        raw.append(0)  # Filter None
        off = y * row_len
        raw.extend(rgb[off : off + row_len])

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    with open(path, "wb") as f:
        f.write(b"\x89PNG\r\n\x1a\n")
        f.write(make_chunk(b"IHDR", ihdr))
        f.write(make_chunk(b"IDAT", zlib.compress(bytes(raw), level=3)))
        f.write(make_chunk(b"IEND", b""))


_DIGITS_3X5 = {
    "0": ("111", "101", "101", "101", "111"),
    "1": ("010", "110", "010", "010", "111"),
    "2": ("111", "001", "111", "100", "111"),
    "3": ("111", "001", "111", "001", "111"),
    "4": ("101", "101", "111", "001", "001"),
    "5": ("111", "100", "111", "001", "111"),
    "6": ("111", "100", "111", "101", "111"),
    "7": ("111", "001", "001", "010", "010"),
    "8": ("111", "101", "111", "101", "111"),
    "9": ("111", "101", "111", "001", "111"),
}


def draw_annotations(width: int, height: int, rgb: bytearray, boxes):
    out = bytearray(rgb)
    scale = max(1, min(3, max(width, height) // 500))
    colors = (
        (255, 59, 48),
        (0, 199, 190),
        (255, 204, 0),
        (52, 199, 89),
        (175, 82, 222),
    )

    def put(px: int, py: int, r: int, g: int, b: int):
        if 0 <= px < width and 0 <= py < height:
            i = (py * width + px) * 3
            out[i] = r
            out[i + 1] = g
            out[i + 2] = b

    for idx, item in enumerate(boxes):
        bx, by, bw, bh = [int(round(v)) for v in item["box"]]
        r, g, b = colors[idx % len(colors)]
        thick = max(1, scale)
        x2 = min(width - 1, bx + bw - 1)
        y2 = min(height - 1, by + bh - 1)
        for t in range(thick):
            for x in range(max(0, bx), x2 + 1):
                put(x, by + t, r, g, b)
                put(x, y2 - t, r, g, b)
            for y in range(max(0, by), y2 + 1):
                put(bx + t, y, r, g, b)
                put(x2 - t, y, r, g, b)

        label = str(idx + 1)
        pad = scale
        lw = len(label) * (4 * scale) + pad * 2
        lh = 5 * scale + pad * 2
        lx = max(0, min(width - lw, bx))
        ly = max(0, by - lh) if by >= lh else min(height - lh, by)
        for yy in range(ly, min(height, ly + lh)):
            for xx in range(lx, min(width, lx + lw)):
                put(xx, yy, r, g, b)
        cx = lx + pad
        cy = ly + pad
        for ch in label:
            glyph = _DIGITS_3X5.get(ch)
            if not glyph:
                continue
            for gy, row in enumerate(glyph):
                for gx, bit in enumerate(row):
                    if bit == "1":
                        for sy in range(scale):
                            for sx in range(scale):
                                put(cx + gx * scale + sx, cy + gy * scale + sy, 255, 255, 255)
            cx += 4 * scale
    return out


def detect_boxes(
    width: int,
    height: int,
    rgb: bytearray,
    edge_thresh: int = 45,
    min_area: int = 120,
    max_boxes: int = 40,
    min_round: float = 0.0,
    dilate: int = 2,
):
    longest = max(width, height)
    step = max(1, longest // 480)
    gw = max(1, width // step)
    gh = max(1, height // step)

    gray = bytearray(gw * gh)
    for y in range(gh):
        sy = min(height - 1, y * step)
        row_off = sy * width * 3
        dst_off = y * gw
        for x in range(gw):
            sx = min(width - 1, x * step)
            i = row_off + sx * 3
            gray[dst_off + x] = (rgb[i] * 77 + rgb[i + 1] * 150 + rgb[i + 2] * 29) >> 8

    # 3x3 Sobel gradient magnitude.
    edge = bytearray(gw * gh)
    t_val = max(8, edge_thresh) * 4
    for y in range(1, gh - 1):
        r0 = (y - 1) * gw
        r1 = y * gw
        r2 = (y + 1) * gw
        for x in range(1, gw - 1):
            gx = (
                -gray[r0 + x - 1] + gray[r0 + x + 1]
                - 2 * gray[r1 + x - 1] + 2 * gray[r1 + x + 1]
                - gray[r2 + x - 1] + gray[r2 + x + 1]
            )
            gy = (
                -gray[r0 + x - 1] - 2 * gray[r0 + x] - gray[r0 + x + 1]
                + gray[r2 + x - 1] + 2 * gray[r2 + x] + gray[r2 + x + 1]
            )
            if abs(gx) + abs(gy) >= t_val:
                edge[r1 + x] = 1

    # Small box dilation merges edge fragments belonging to one button/icon/object.
    mask = edge
    for _ in range(max(0, min(4, dilate))):
        nxt = bytearray(gw * gh)
        for y in range(1, gh - 1):
            row = y * gw
            for x in range(1, gw - 1):
                if (
                    mask[row + x]
                    or mask[row + x - 1]
                    or mask[row + x + 1]
                    or mask[row - gw + x]
                    or mask[row + gw + x]
                ):
                    nxt[row + x] = 1
        mask = nxt

    visited = bytearray(gw * gh)
    total_area = width * height
    candidates = []
    q = collections.deque()

    for y in range(1, gh - 1):
        row = y * gw
        for x in range(1, gw - 1):
            start = row + x
            if not mask[start] or visited[start]:
                continue
            visited[start] = 1
            q.clear()
            q.append(start)
            minx = maxx = x
            miny = maxy = y
            edge_cells = 0
            boundary_pts = []

            while q:
                cur = q.popleft()
                cx = cur % gw
                cy = cur // gw
                edge_cells += 1
                if cx < minx:
                    minx = cx
                if cx > maxx:
                    maxx = cx
                if cy < miny:
                    miny = cy
                if cy > maxy:
                    maxy = cy

                neighbors = 0
                if cx > 0 and mask[cur - 1]:
                    neighbors += 1
                    if not visited[cur - 1]:
                        visited[cur - 1] = 1
                        q.append(cur - 1)
                if cx + 1 < gw and mask[cur + 1]:
                    neighbors += 1
                    if not visited[cur + 1]:
                        visited[cur + 1] = 1
                        q.append(cur + 1)
                if cy > 0 and mask[cur - gw]:
                    neighbors += 1
                    if not visited[cur - gw]:
                        visited[cur - gw] = 1
                        q.append(cur - gw)
                if cy + 1 < gh and mask[cur + gw]:
                    neighbors += 1
                    if not visited[cur + gw]:
                        visited[cur + gw] = 1
                        q.append(cur + gw)
                if neighbors < 4:
                    boundary_pts.append((cx, cy))

            bx = minx * step
            by = miny * step
            bw = (maxx - minx + 1) * step
            bh = (maxy - miny + 1) * step
            box_area = bw * bh
            if box_area < min_area or box_area > total_area * 0.65:
                continue
            if bw < 8 or bh < 8:
                continue

            # Combine bounding-box aspect ratio with radial consistency of outer boundary points.
            aspect = min(bw, bh) / max(bw, bh)
            rcx = (minx + maxx) / 2.0
            rcy = (miny + maxy) / 2.0
            if len(boundary_pts) >= 8:
                dists = [math.hypot(px - rcx, py - rcy) for px, py in boundary_pts]
                # Focus on outer contour half so inner rings of dilated outlines don't skew variance.
                dists.sort()
                outer = dists[len(dists) // 2 :]
                mean_r = sum(outer) / len(outer)
                if mean_r > 0:
                    var = sum((d - mean_r) ** 2 for d in outer) / len(outer)
                    cv = math.sqrt(var) / mean_r
                    roundness = max(0.0, min(1.0, aspect * (1.0 - min(1.0, cv * 2.5))))
                else:
                    roundness = 0.0
            else:
                roundness = aspect * 0.5
            if roundness < min_round:
                continue

            candidates.append(
                {
                    "x": round(bx + bw / 2.0, 1),
                    "y": round(by + bh / 2.0, 1),
                    "box": [bx, by, bw, bh],
                    "area": box_area,
                    "roundness": round(roundness, 3),
                }
            )

    # Sort larger containers first to suppress tiny redundant sub-boxes inside small icons,
    # while keeping distinct elements inside large containers (panels/cards).
    candidates.sort(key=lambda c: c["area"], reverse=True)
    kept = []
    for c in candidates:
        cx, cy, cw, ch = c["box"]
        redundant = False
        for k in kept:
            kx, ky, kw, kh = k["box"]
            if cx >= kx - 4 and cy >= ky - 4 and cx + cw <= kx + kw + 4 and cy + ch <= ky + kh + 4:
                # If the parent is compact or the child covers most of it, drop duplicate.
                if k["area"] < 25000 or c["area"] > k["area"] * 0.55:
                    redundant = True
                    break
        if not redundant:
            kept.append(c)

    # Keep top max_boxes by salience (area), then order reading-order (top-to-bottom, left-to-right).
    kept = kept[: max(1, max_boxes)]
    kept.sort(key=lambda c: (c["box"][1] // 24, c["box"][0]))
    for idx, item in enumerate(kept, start=1):
        item["id"] = f"v{idx}"
    return kept


def main():
    p = argparse.ArgumentParser(description="Zero-dependency visual UI box detector for PNG screenshots")
    p.add_argument("image", help="Input PNG screenshot path")
    p.add_argument("--annotate", help="Optional output PNG path with numbered bounding boxes")
    p.add_argument("--max-boxes", type=int, default=40, help="Maximum boxes to return (default 40)")
    p.add_argument("--edge-thresh", type=int, default=45, help="Sobel edge threshold (default 45)")
    p.add_argument("--min-area", type=int, default=120, help="Minimum bounding-box area in px^2 (default 120)")
    p.add_argument("--min-round", type=float, default=0.0, help="Minimum roundness filter 0..1 (default 0.0)")
    p.add_argument("--dilate", type=int, default=2, help="Edge dilation passes 0..4 (default 2)")
    args = p.parse_args()

    w, h, rgb = decode_png(args.image)
    boxes = detect_boxes(
        w,
        h,
        rgb,
        edge_thresh=args.edge_thresh,
        min_area=args.min_area,
        max_boxes=args.max_boxes,
        min_round=args.min_round,
        dilate=args.dilate,
    )
    if args.annotate:
        ann = draw_annotations(w, h, rgb, boxes)
        encode_png_rgb(args.annotate, w, h, ann)

    out = {"width": w, "height": h, "count": len(boxes), "boxes": boxes}
    if args.annotate:
        out["annotated_path"] = args.annotate
    json.dump(out, sys.stdout, indent=2)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
