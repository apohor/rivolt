#!/usr/bin/env python3
"""App Store screenshots: a raw simulator screenshot of a demo screen, framed at the device's exact pixel size with a short
label and a headline above, the screen in a plain phone outline running off the bottom edge, one part of that same screen shown
larger over it (the callout), and the honest "Sample truck, generated data" line at the foot.

usage: store_shots.py <raw dir> <out dir> <dark|light> [only-name ...]
The raw dir holds <name>-<mode>.png for each shot in SHOTS (the demo truck's screens, shot in a simulator)."""
import os
import sys

from PIL import Image, ImageDraw, ImageFilter, ImageFont

FONTS = os.path.join(os.path.dirname(__file__), "..", "Rivolt", "Resources", "Fonts")


class Shot:
    """One screenshot. `headline` marks the words drawn in the accent colour with {braces}. `callout` is the part of the raw screen
    shown larger, as (top, bottom) in points from the top of the screen (the same on every iPhone size: only the width differs);
    None for no callout. `crop` shows only the sign-in card (the trust shot), without a phone outline. `pro` marks a Rivolt Pro
    feature: a "Pro" tag above the headline and "Pro · " before the caption (guideline 2.3.2: say which featured items need a
    purchase). No price: prices differ by storefront. `sub` is an optional line in the muted colour under the headline.
    `callout_small` replaces `callout` on the 6.3" screen, where the sheet sits lower and shows less. `cap` is the lowest the callout
    may reach, as a fraction of the picture height."""

    def __init__(self, name, label, headline, callout=None, footer=True, crop=False, pro=False, sub="", callout_small=None, cap=0.9):
        self.name, self.label, self.headline, self.callout, self.footer, self.crop, self.pro, self.sub = name, label, headline, callout, footer, crop, pro, sub
        self.callout_small, self.cap = callout_small, cap

    @property
    def caption(self):
        """The headline as plain words (listing.md's caption list)."""
        return ("Pro · " if self.pro else "") + self.headline.replace("{", "").replace("}", "")


# In App Store order: the app's own tab order, Now, Activity (a drive, a charge), Money, Plan, Truck, then the trust card (owner,
# Dec 11). The trip planner is the one Pro feature shown, tagged. The words follow listing.md's rules (no comparison, no safety claim; prices are what Rivian billed,
# otherwise a rate or a labelled estimate) and its caption list.
SHOTS = [
    Shot("now", "NOW", "Your Rivian's {charge and range}, live", callout=(210, 440)),
    Shot("drive", "ACTIVITY", "Each drive: {route, speed and energy}", callout=(264, 512)),
    Shot("charge", "CHARGES", "Each charge with its {kWh and cost}", callout=(194, 460)),
    Shot("money", "MONEY", "Your {charging costs}, month by month", callout=(210, 390)),
    # The Plan shot is the sample trip on the map with the radar on (owner, Dec 11: headline and subline picked from his options).
    Shot("plan", "TRIP PLANNER", "See how {weather} changes your range", callout=(470, 866), pro=True,
         sub="Arrival charge adjusted for cold, wind and rain", callout_small=(440, 658), cap=0.94),
    Shot("truck", "TRUCK", "Know your truck's {parked drain}", callout=(194, 445)),
    # Last, in the owner's words (Dec 11). The app's only Rivian writes are sign-in ones (Login, LoginWithOTP, CreateCSRFToken).
    Shot("trust", "", "Read-only. {Never sends commands} to your truck. Your Rivian password isn't stored.",
         footer=False, crop=True),
]
# Where each screen's own title row ends, in points: a callout starts no higher, so the screen's name stays in view.
TITLE_BOTTOM_PT = 196
FOOTER = "Sample truck, generated data"
PALETTE = {
    "dark": {"canvas": (11, 15, 21), "text": (245, 245, 245), "muted": (146, 146, 146), "accent": (94, 233, 181),
             "bezel": (30, 35, 44), "edge": (64, 71, 84), "shadow": (0, 0, 0, 170), "glow": 46, "on_accent": (11, 15, 21)},
    "light": {"canvas": (233, 236, 241), "text": (23, 23, 23), "muted": (99, 99, 99), "accent": (0, 106, 73),
              "bezel": (24, 27, 33), "edge": (200, 205, 214), "shadow": (20, 30, 40, 90), "glow": 30, "on_accent": (255, 255, 255)},
}


def font(name, px):
    return ImageFont.truetype(os.path.join(FONTS, name), int(px))


def words(headline):
    """[(word, accent?)] from a headline whose accent words are in {braces}."""
    out, accent = [], False
    for raw in headline.split():
        w = raw
        if w.startswith("{"):
            accent, w = True, w[1:]
        end = w.endswith("}") or w.rstrip(".,").endswith("}")
        w = w.replace("}", "")
        out.append((w, accent))
        if end:
            accent = False
    return out


def wrap(draw, items, fnt, width):
    """Lines of (word, accent) that fit `width`, balanced so the last line is not a lone word where that can be helped."""
    def lay(limit):
        lines, cur = [], []
        for it in items:
            t = " ".join(w for w, _ in cur + [it])
            if cur and draw.textlength(t, font=fnt) > limit:
                lines.append(cur)
                cur = [it]
            else:
                cur.append(it)
        lines.append(cur)
        return lines

    lines = lay(width)
    # Narrow the box while the line count holds: lines of more even length read better than a long line over one word.
    limit = width
    while len(lines) > 1:
        trial = lay(limit * 0.96)
        if len(trial) != len(lines):
            break
        lines, limit = trial, limit * 0.96
    return lines


def draw_lines(d, lines, fnt, y, line_h, W, pal):
    space = d.textlength(" ", font=fnt)
    for ln in lines:
        total = sum(d.textlength(w, font=fnt) for w, _ in ln) + space * (len(ln) - 1)
        x = (W - total) / 2
        for w, accent in ln:
            d.text((x, y), w, font=fnt, fill=pal["accent"] if accent else pal["text"])
            x += d.textlength(w, font=fnt) + space
        y += line_h
    return y


def glow(canvas, pal):
    """A soft accent light behind the headline, as on the app's own sign-in page."""
    W, H = canvas.size
    layer = Image.new("RGBA", (W, H), (0, 0, 0, 0))
    ImageDraw.Draw(layer).ellipse((-W * 0.25, -H * 0.16, W * 1.25, H * 0.30), fill=pal["accent"] + (pal["glow"],))
    canvas.alpha_composite(layer.filter(ImageFilter.GaussianBlur(W * 0.12)))


def rounded(img, radius):
    mask = Image.new("L", img.size, 0)
    ImageDraw.Draw(mask).rounded_rectangle((0, 0, img.size[0] - 1, img.size[1] - 1), radius=radius, fill=255)
    out = img.convert("RGBA")
    out.putalpha(mask)
    return out


def shadowed(canvas, img, xy, radius, pal, spread):
    """Pastes `img` (RGBA) at xy over a soft shadow."""
    W, H = canvas.size
    sh = Image.new("RGBA", (W, H), (0, 0, 0, 0))
    x, y = xy
    ImageDraw.Draw(sh).rounded_rectangle((x, y + spread * 0.4, x + img.size[0], y + img.size[1] + spread * 0.4), radius=radius, fill=pal["shadow"])
    canvas.alpha_composite(sh.filter(ImageFilter.GaussianBlur(spread)))
    canvas.alpha_composite(img, (int(x), int(y)))


def card_box(shot):
    """The sign-in card's box (left, top, right, bottom): from a point inside it, the run of pixels of about the card's own fill,
    up, down, left and right. The page's glow, the status bar and the card's shadow differ from the fill by more and are left out."""
    W, H = shot.size
    ref_x, ref_y = int(W * 0.06), int(H * 0.35)
    ref = shot.getpixel((ref_x, ref_y))
    # The dark card has a visible gradient (it needs room) and sits close to its page; the light card is nearly the page's colour.
    tol = 10 if max(ref) < 64 else 3

    def fill(x, y):
        return max(abs(p - q) for p, q in zip(shot.getpixel((x, y)), ref)) <= tol

    top, bottom = ref_y, ref_y
    while top > 0 and fill(ref_x, top - 1):
        top -= 1
    while bottom < H - 1 and fill(ref_x, bottom + 1):
        bottom += 1
    left, right = ref_x, ref_x
    for y in range(top + 1, bottom, max(1, int(H * 0.01))):  # rows with text in them stop the run early; blank rows give the card's width
        if not fill(ref_x, y):
            continue
        l, r = ref_x, ref_x
        while l > 0 and fill(l - 1, y):
            l -= 1
        while r < W - 1 and fill(r + 1, y):
            r += 1
        left, right = min(left, l), max(right, r)
    if bottom - top < H * 0.2 or right - left < W * 0.6:
        raise SystemExit("no sign-in card found in the picture")
    return left, top, right + 1, bottom + 1


def frame(raw_path, spec, mode):
    pal = PALETTE[mode]
    raw = Image.open(raw_path).convert("RGB")
    W, H = raw.size
    pt = W / (440 if W >= 1290 else 402)  # pixels per point: the 6.9" screen is 440 points wide, the 6.3" one 402
    canvas = Image.new("RGBA", (W, H), pal["canvas"] + (255,))
    glow(canvas, pal)
    d = ImageDraw.Draw(canvas)

    label_font = font("GeistMono-Medium.ttf", W * 0.03)
    head_font = font("Geist-SemiBold.ttf", W * (0.072 if spec.crop else 0.08))
    lines = wrap(d, words(spec.headline), head_font, W * 0.86)
    line_h = head_font.size * 1.14

    if spec.crop:
        # The sign-in card alone, as a panel: the label, headline and card are one block, centred on the picture.
        card = raw.crop(card_box(raw))
        scale = min(W * 0.9 / card.size[0], 1.2)
        card = card.resize((int(card.size[0] * scale), int(card.size[1] * scale)), Image.LANCZOS)
        block = label_font.size * 1.8 + len(lines) * line_h + H * 0.04 + card.size[1]
        y = max(H * 0.05, (H - block) / 2)
        y = label(d, spec.label, label_font, y, W, pal)
        y = draw_lines(d, lines, head_font, y, line_h, W, pal) + H * 0.04
        shadowed(canvas, rounded(card, int(W * 0.03)), ((W - card.size[0]) / 2, y), int(W * 0.03), pal, W * 0.03)
        return canvas.convert("RGB")

    y = label(d, spec.label, label_font, H * 0.052, W, pal)
    if spec.pro:
        y = pro_tag(d, label_font, y - label_font.size * 0.5, W, pal)
    y = draw_lines(d, lines, head_font, y, line_h, W, pal)
    if spec.sub:
        sub_font = font("Geist-Regular.ttf", W * 0.04)
        sub_lines = wrap(d, [(w, False) for w in spec.sub.split()], sub_font, W * 0.86)
        y = draw_lines(d, [[(w, False) for w, _ in ln] for ln in sub_lines], sub_font, y + sub_font.size * 0.1, sub_font.size * 1.3, W, dict(pal, text=pal["muted"])) + sub_font.size * 0.3

    # The phone: the whole screen at 80% of the width in a plain outline (not Apple's device art), running off the bottom edge.
    phone_top = y + H * 0.03
    sw = int(W * 0.80)
    scale = sw / W
    screen = raw.resize((sw, int(H * scale)), Image.LANCZOS)
    bezel = int(W * 0.016)
    radius = int(sw * 0.12)
    px = (W - sw) // 2
    body = Image.new("RGBA", (sw + 2 * bezel, screen.size[1] + 2 * bezel), (0, 0, 0, 0))
    ImageDraw.Draw(body).rounded_rectangle((0, 0, body.size[0] - 1, body.size[1] - 1), radius=radius + bezel, fill=pal["bezel"] + (255,),
                                           outline=pal["edge"], width=max(2, W // 440))
    body.alpha_composite(rounded(screen, radius), (bezel, bezel))
    shadowed(canvas, body, (px - bezel, phone_top - bezel), radius + bezel, pal, W * 0.04)

    # The callout: one part of the same screen, larger, over the phone at about the height it sits on the screen.
    if spec.callout:
        top_pt, bottom_pt = spec.callout_small if (spec.callout_small and W < 1290) else spec.callout
        inset = 10 * pt
        part = raw.crop((int(inset), int(top_pt * pt - 4 * pt), int(W - inset), int(bottom_pt * pt + 4 * pt)))
        cw = int(W * 0.92)
        part = part.resize((cw, int(part.size[1] * cw / part.size[0])), Image.LANCZOS)
        cy = min(phone_top + max(top_pt, TITLE_BOTTOM_PT) * pt * scale, H * spec.cap - part.size[1])
        r = int(W * 0.035)
        framed = rounded(part, r)
        ImageDraw.Draw(framed).rounded_rectangle((0, 0, cw - 1, part.size[1] - 1), radius=r, outline=pal["accent"] + (150,), width=max(3, W // 330))
        shadowed(canvas, framed, ((W - cw) / 2, cy), r, pal, W * 0.05)

    # The foot: the phone fades into the page, with the sample-data line on top.
    if spec.footer:
        fade_h = int(H * 0.12)
        fade = Image.new("RGBA", (W, fade_h), (0, 0, 0, 0))
        fd = ImageDraw.Draw(fade)
        for i in range(fade_h):
            # Opaque by the footer line, so the screen's tab bar never shows through the words.
            fd.line((0, i, W, i), fill=pal["canvas"] + (int(255 * min(1, (i / (fade_h * 0.6)) ** 1.3)),))
        canvas.alpha_composite(fade, (0, H - fade_h))
        ff = font("Geist-Regular.ttf", W * 0.028)
        w = d.textlength(FOOTER, font=ff)
        d.text(((W - w) / 2, H * 0.958), FOOTER, font=ff, fill=pal["muted"])
    return canvas.convert("RGB")


def label(d, text, fnt, y, W, pal):
    """The small label above the headline, spaced out, in the accent colour. Returns the y below it."""
    if not text:
        return y
    spacing = fnt.size * 0.12
    total = sum(d.textlength(c, font=fnt) for c in text) + spacing * (len(text) - 1)
    x = (W - total) / 2
    for c in text:
        d.text((x, y), c, font=fnt, fill=pal["accent"])
        x += d.textlength(c, font=fnt) + spacing
    return y + fnt.size * 1.8


def pro_tag(d, fnt, y, W, pal):
    """A "Pro" pill in the accent colour, centred, its text in the palette's on-accent colour (contrast about 12:1 dark, 6.6:1
    light; the light page colour on the light accent would be about 3:1). Returns the y below it."""
    tf = font("Geist-SemiBold.ttf", fnt.size * 1.25)
    tw = d.textlength("Pro", font=tf)
    pw, ph = tw + fnt.size * 1.6, tf.size * 1.6
    x = (W - pw) / 2
    d.rounded_rectangle((x, y, x + pw, y + ph), radius=ph / 2, fill=pal["accent"])
    d.text(((W - tw) / 2, y + (ph - tf.size) / 2 - tf.size * 0.08), "Pro", font=tf, fill=pal["on_accent"])
    return y + ph + fnt.size * 0.9


def main():
    raw, out, mode = sys.argv[1], sys.argv[2], sys.argv[3]
    only = set(sys.argv[4:])
    os.makedirs(out, exist_ok=True)
    made = 0
    for spec in SHOTS:
        if only and spec.name not in only:
            continue
        src = os.path.join(raw, f"{spec.name}-{mode}.png")
        if not os.path.exists(src):
            print(f"missing {src}", file=sys.stderr)
            continue
        img = frame(src, spec, mode)
        img.save(os.path.join(out, f"{spec.name}-{mode}.png"), optimize=True)
        made += 1
        print(f"{spec.name}-{mode}: {img.size[0]}x{img.size[1]}")
    sys.exit(0 if made else 1)


if __name__ == "__main__":
    main()
