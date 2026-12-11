#!/usr/bin/env python3
"""The promoted in-app purchase image for Rivolt Pro (App Store Connect, one per product; monthly and yearly use the same one):
1024 x 1024, RGB, no transparency, square corners (the App Store rounds them). Apple's rules for it: no price, no "free" or
"sale", no picture of the App Store, readable small. Rivolt's own look: the dark page, its glow, the bolt mark and Geist.

usage: pro_promo.py <out.png>"""
import math
import os
import sys

from PIL import Image, ImageDraw, ImageFilter, ImageFont

FONTS = os.path.join(os.path.dirname(__file__), "..", "Rivolt", "Resources", "Fonts")
SIZE = 1024
CANVAS = (11, 15, 21)
ACCENT = (94, 233, 181)
TEXT = (245, 245, 245)
MUTED = (160, 168, 178)
# The bolt of the brand mark in its 64 x 64 box (ThemeLogo in ios/Rivolt/Theme/ThemeChrome.swift, the web's Logo).
BOLT = [(36, 10), (18, 36), (30, 36), (26, 54), (46, 26), (34, 26)]
# A route drawn as a gentle curve across the lower part, with two charging stops on it: a picture of a planned trip, not a real one.
ROUTE = [(-0.05 + i * 0.011, 0.845 + 0.045 * math.sin(i * 0.11) - 0.0006 * i) for i in range(101)]
STOPS = [30, 72]


def font(name, px):
    return ImageFont.truetype(os.path.join(FONTS, name), int(px))


def make():
    img = Image.new("RGBA", (SIZE, SIZE), CANVAS + (255,))
    glow = Image.new("RGBA", (SIZE, SIZE), (0, 0, 0, 0))
    ImageDraw.Draw(glow).ellipse((SIZE * 0.05, SIZE * 0.02, SIZE * 0.95, SIZE * 0.62), fill=ACCENT + (58,))
    img.alpha_composite(glow.filter(ImageFilter.GaussianBlur(SIZE * 0.11)))
    d = ImageDraw.Draw(img)

    # The mark: the bolt in its rounded square, centred in the upper part.
    box = SIZE * 0.25
    x0, y0 = (SIZE - box) / 2, SIZE * 0.13
    s = box / 64
    stroke = max(4, int(3 * s))
    d.rounded_rectangle((x0 + 4 * s, y0 + 4 * s, x0 + 60 * s, y0 + 60 * s), radius=14 * s, outline=ACCENT + (120,), width=stroke)
    d.polygon([(x0 + px * s, y0 + py * s) for px, py in BOLT], fill=ACCENT)

    # "Rivolt Pro", large, with Pro in the accent colour; one short line under it.
    big = font("Geist-SemiBold.ttf", SIZE * 0.15)
    w1, w2, gap = d.textlength("Rivolt", font=big), d.textlength("Pro", font=big), SIZE * 0.035
    x = (SIZE - (w1 + gap + w2)) / 2
    ty = SIZE * 0.44
    d.text((x, ty), "Rivolt", font=big, fill=TEXT)
    d.text((x + w1 + gap, ty), "Pro", font=big, fill=ACCENT)
    small = font("Geist-Medium.ttf", SIZE * 0.05)
    line = "Trip planner and full history"
    d.text(((SIZE - d.textlength(line, font=small)) / 2, SIZE * 0.635), line, font=small, fill=MUTED)

    # The route and its stops, faint enough to sit behind nothing.
    pts = [(px * SIZE, py * SIZE) for px, py in ROUTE]
    d.line(pts, fill=(52, 120, 98), width=int(SIZE * 0.012), joint="curve")
    r = SIZE * 0.024
    for i in STOPS:
        cx, cy = pts[i]
        d.ellipse((cx - r * 1.7, cy - r * 1.7, cx + r * 1.7, cy + r * 1.7), fill=CANVAS)
        d.ellipse((cx - r, cy - r, cx + r, cy + r), fill=ACCENT)
    return img.convert("RGB")


def main():
    out = sys.argv[1]
    img = make()
    img.save(out, optimize=True)
    print(f"{out}: {img.size[0]}x{img.size[1]} {img.mode}")


if __name__ == "__main__":
    main()
