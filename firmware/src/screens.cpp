#include "screens.h"

#include <LittleFS.h>
#include <Seeed_GFX.h>
#include <qrcode.h>

#include "font/GFXFF/FreeSans12pt7b.h"
#include "font/GFXFF/FreeSans18pt7b.h"
#include "font/GFXFF/FreeSansBold18pt7b.h"
#include "font/GFXFF/FreeSansBold24pt7b.h"
#include "bitmaps.h"
#include "netlog.h"
#include "panel/Panel_EPaper.h"

#define LOG(fmt, ...) netlog::printf("[screen] " fmt "\n", ##__VA_ARGS__)

namespace screens {

static const size_t FRAME_BYTES = 800 * 480 / 2;
static Seeed_GFX* g_d = nullptr;
static Shown g_shown = Shown::Unknown;
static bool g_ready = false;        // the panel answered and the display object exists
static bool g_panelMissing = false; // the last begin or refresh showed no panel
static const uint32_t MIN_REAL_REFRESH_MS = 5000;
static uint32_t g_lastTry = 0;

static Panel_EPaper& epaper() { return static_cast<Panel_EPaper&>(g_d->panel()); }

static bool tryBegin() {
    g_lastTry = millis() | 1;
    if (!g_d->begin()) {
        LOG("display.begin failed: %s (is the panel connected?)", g_d->lastResult().message);
        g_panelMissing = true;
        return false;
    }
    g_ready = true;
    LOG("panel %dx%d ready", g_d->width(), g_d->height());
    return true;
}

bool begin(Seeed_GFX& display) {
    g_d = &display;
    return tryBegin();
}

// battery wakes: remember the display, start the panel only when there is something to draw
void attach(Seeed_GFX& display) { g_d = &display; }

bool ready() { return g_ready; }

// Before any drawing: without a panel, everything here must be skipped, never crash. A missing
// panel is tried again before a draw, at most every 5 minutes (each try blocks about 30 s).
static bool ensureReady() {
    if (g_ready) return true;
    if (g_d && (!g_lastTry || millis() - g_lastTry > 5UL * 60 * 1000)) return tryBegin();
    return false;
}

Shown shown() { return g_shown; }

// A real full refresh on this panel takes about 30 s. One that "finishes" much faster means
// nothing answered: with no panel attached the BUSY pin can float to "ready" (seen after deep
// sleep), and the library would report success for a picture nobody drew.

static bool refresh(const char* what, Shown s) {
    LOG("refreshing: %s", what);
    uint32_t t = millis();
    GfxResult r = g_d->refresh();
    uint32_t took = millis() - t;
    LOG("  %s in %lu ms", r ? "done" : r.message, took);
    g_d->panel().sleep();  // panel off until the next picture (the library also powers it down)
    bool ok = (bool)r && took >= MIN_REAL_REFRESH_MS;
    g_panelMissing = !ok;
    if (r && !ok) LOG("  too fast for a real refresh: no panel connected?");
    if (ok) g_shown = s;
    return ok;
}

const char* panelState() {
    if (!g_ready && g_lastTry) return "not connected";
    if (g_panelMissing) return "not connected";
    return g_ready ? "ok" : "unknown";
}

static void text(const GFXfont* f, uint16_t color, int x, int y, const String& s, uint8_t datum = TL_DATUM) {
    g_d->setFreeFont(f);
    g_d->setTextColor(color);
    g_d->setTextDatum(datum);
    g_d->drawString(s, x, y);
}

// ---------------------------------------------------------------- QR

static int g_qrX, g_qrY, g_qrBox;

static void drawQr(esp_qrcode_handle_t qr) {
    int n = esp_qrcode_get_size(qr);
    // the screen around the code is white, so the box only needs a 1-module margin
    int scale = g_qrBox / (n + 2);
    int px = n * scale;
    int x0 = g_qrX + (g_qrBox - px) / 2, y0 = g_qrY + (g_qrBox - px) / 2;
    for (int y = 0; y < n; y++)
        for (int x = 0; x < n; x++)
            if (esp_qrcode_get_module(qr, x, y)) g_d->fillRect(x0 + x * scale, y0 + y * scale, scale, scale, TFT_BLACK);
    LOG("QR %dx%d modules, %d px per module, %d px wide", n, n, scale, px);
}

static bool qr(const String& payload, int x, int y, int box) {
    g_qrX = x; g_qrY = y; g_qrBox = box;
    esp_qrcode_config_t cfg = ESP_QRCODE_CONFIG_DEFAULT();
    cfg.display_func = drawQr;
    cfg.max_qrcode_version = 10;
    cfg.qrcode_ecc_level = ESP_QRCODE_ECC_MED;
    esp_err_t e = esp_qrcode_generate(&cfg, payload.c_str());
    if (e != ESP_OK) LOG("QR encode failed: %d", e);
    return e == ESP_OK;
}

// ---------------------------------------------------------------- screens

void drawSetup(const String& apSsid, const String& apPass, const String& qrPayload) {
    if (!ensureReady()) return;
    Seeed_GFX& d = *g_d;
    d.fillScreen(TFT_WHITE);

    // left: QR code and, below it, the network written out
    const int qx = 24, qy = 16, qbox = 300;
    qr(qrPayload, qx, qy, qbox);
    const int lx = 52;
    text(&FreeSans12pt7b, TFT_BLACK, lx, 320, "Network");
    text(&FreeSansBold18pt7b, TFT_BLACK, lx, 346, apSsid);
    text(&FreeSans12pt7b, TFT_BLACK, lx, 392, "Password");
    text(&FreeSansBold18pt7b, TFT_BLACK, lx, 418, apPass);

    // right: what to do
    const int x = 372;
    text(&FreeSansBold24pt7b, TFT_BLACK, x, 48, "Connect to Wi-Fi");
    d.fillRect(x, 108, 390, 4, TFT_BLUE);
    text(&FreeSansBold18pt7b, TFT_BLACK, x, 140, "1. Scan the code");
    text(&FreeSans12pt7b, TFT_BLACK, x + 32, 182, "with your phone's camera");
    text(&FreeSansBold18pt7b, TFT_BLACK, x, 236, "2. Choose your network");
    text(&FreeSans12pt7b, TFT_BLACK, x + 32, 278, "on the page that opens");
    text(&FreeSans12pt7b, TFT_BLACK, x + 32, 306, "(or open 192.168.4.1)");
    text(&FreeSans12pt7b, TFT_BLACK, x, 404, "The frame needs 2.4 GHz Wi-Fi.");

    refresh("setup", Shown::Setup);
}

void drawConnected(const String& ssid, const String& note) {
    if (!ensureReady()) return;
    Seeed_GFX& d = *g_d;
    d.fillScreen(TFT_WHITE);
    const int dy = note.length() ? -30 : 0;
    // check mark
    d.drawWideLine(330, 200 + dy, 375, 245 + dy, 22, TFT_GREEN, TFT_WHITE);
    d.drawWideLine(375, 245 + dy, 470, 140 + dy, 22, TFT_GREEN, TFT_WHITE);
    text(&FreeSansBold24pt7b, TFT_BLACK, 400, 300 + dy, "Connected", TC_DATUM);
    text(&FreeSans18pt7b, TFT_BLACK, 400, 360 + dy, ssid, TC_DATUM);
    if (note.length()) text(&FreeSans12pt7b, TFT_BLACK, 400, 420, note, TC_DATUM);
    refresh("connected", Shown::Connected);
}

void drawMessage(const char* title, const char* line) {
    if (!ensureReady()) return;
    g_d->fillScreen(TFT_WHITE);
    text(&FreeSansBold24pt7b, TFT_BLACK, 400, 190, title, TC_DATUM);
    text(&FreeSans18pt7b, TFT_BLACK, 400, 260, line, TC_DATUM);
    refresh("message", Shown::Message);
}

// small "no Wi-Fi" mark: three arcs with a red slash, bottom-right corner
static void offlineMark() {
    Seeed_GFX& d = *g_d;
    const int w = 64, x = 800 - w - 12, y = 480 - w - 12;
    d.fillRoundRect(x, y, w, w, 10, TFT_WHITE);
    d.drawRoundRect(x, y, w, w, 10, TFT_BLACK);
    const int cx = x + w / 2, cy = y + 50;
    // TFT_eSPI-style angles: 0 at 6 o'clock, clockwise; the top quarter is 135..225
    d.drawArc(cx, cy, 36, 30, 135, 225, TFT_BLACK, TFT_WHITE, false);
    d.drawArc(cx, cy, 24, 18, 135, 225, TFT_BLACK, TFT_WHITE, false);
    d.fillCircle(cx, cy - 4, 5, TFT_BLACK);
    d.drawWideLine(x + 14, y + 12, x + w - 14, y + w - 10, 6, TFT_RED, TFT_WHITE);
}

// small battery in the top-right corner, nearly empty (red), on a white tag
static void lowBatteryMark() {
    Seeed_GFX& d = *g_d;
    const int x = 800 - 12 - 66, y = 12;
    d.fillRoundRect(x, y, 66, 36, 8, TFT_WHITE);
    d.drawRoundRect(x, y, 66, 36, 8, TFT_BLACK);
    d.drawRect(x + 9, y + 9, 42, 18, TFT_BLACK);
    d.drawRect(x + 10, y + 10, 40, 16, TFT_BLACK);
    d.fillRect(x + 51, y + 14, 5, 8, TFT_BLACK);
    d.fillRect(x + 12, y + 12, 7, 12, TFT_RED);
}

static void marks(int m) {
    if (m & MARK_OFFLINE) offlineMark();
    if (m & MARK_LOW_BATTERY) lowBatteryMark();
}

static const char* label(const char* base, int m) {
    static char buf[64];
    snprintf(buf, sizeof buf, "%s%s%s", base, m & MARK_OFFLINE ? " + offline mark" : "", m & MARK_LOW_BATTERY ? " + low-battery mark" : "");
    return buf;
}

void drawChargeMe(int pct) {
    if (!ensureReady()) return;
    Seeed_GFX& d = *g_d;
    d.fillScreen(TFT_WHITE);
    // a big, nearly empty battery
    const int bx = 400 - 110, by = 70;
    d.fillRoundRect(bx, by, 200, 100, 14, TFT_BLACK);
    d.fillRoundRect(bx + 10, by + 10, 180, 80, 8, TFT_WHITE);
    d.fillRoundRect(bx + 200, by + 30, 20, 40, 6, TFT_BLACK);
    d.fillRect(bx + 18, by + 18, 22, 64, TFT_RED);
    d.drawBitmap(400 - CHARGE_GR_W / 2, 215, CHARGE_GR, CHARGE_GR_W, CHARGE_GR_H, TFT_BLACK);
    d.drawBitmap(400 - CHARGE_EN_W / 2, 310, CHARGE_EN, CHARGE_EN_W, CHARGE_EN_H, TFT_BLACK);
    d.drawBitmap(400 - CHARGE_HINT_W / 2, 390, CHARGE_HINT, CHARGE_HINT_W, CHARGE_HINT_H, TFT_BLACK);
    char b[16];
    snprintf(b, sizeof b, "%d%%", pct);
    text(&FreeSans12pt7b, TFT_RED, 400, 440, b, TC_DATUM);
    refresh("charge me", Shown::Message);
}

bool drawPicture(const String& path, int withMarks) {
    if (!ensureReady()) return false;
    File f = LittleFS.open(path, "r");
    if (!f || f.size() != FRAME_BYTES) {
        LOG("%s missing or wrong size (%u)", path.c_str(), f ? (unsigned)f.size() : 0);
        return false;
    }
    uint8_t* fb = epaper().frameBuffer();
    if (!fb || epaper().frameBufferSize() != FRAME_BYTES) {
        LOG("unexpected frame buffer (%u bytes)", (unsigned)epaper().frameBufferSize());
        return false;
    }
    size_t n = f.read(fb, FRAME_BYTES);
    f.close();
    if (n != FRAME_BYTES) return false;
    marks(withMarks);
    return refresh(label("picture", withMarks), Shown::Picture);
}

bool drawFrame(const uint8_t* data, int withMarks) {
    if (!ensureReady()) return false;
    uint8_t* fb = epaper().frameBuffer();
    if (!fb || epaper().frameBufferSize() != FRAME_BYTES) return false;
    memcpy(fb, data, FRAME_BYTES);
    marks(withMarks);
    return refresh(label("server picture", withMarks), Shown::Picture);
}

bool loadPicture(const String& path) {
    if (!g_ready) return false;  // at boot: never try to start a missing panel just to load
    File f = LittleFS.open(path, "r");
    uint8_t* fb = epaper().frameBuffer();
    if (!f || f.size() != FRAME_BYTES || !fb) return false;
    size_t n = f.read(fb, FRAME_BYTES);
    f.close();
    if (n != FRAME_BYTES) return false;
    g_shown = Shown::Picture;
    LOG("loaded %s into the frame buffer (no redraw)", path.c_str());
    return true;
}

void dumpFrameBuffer() {
    if (!g_ready) return;
    uint8_t* fb = epaper().frameBuffer();
    if (!fb) return;
    Serial.setTxTimeoutMs(500);  // block instead of dropping bytes while the host reads
    Serial.printf("\nFBDUMP %u\n", (unsigned)FRAME_BYTES);
    Serial.flush();
    for (size_t i = 0; i < FRAME_BYTES; i += 512) {
        Serial.write(fb + i, std::min<size_t>(512, FRAME_BYTES - i));
    }
    Serial.flush();
    Serial.printf("\nFBDUMP END\n");
    Serial.setTxTimeoutMs(0);
}

}  // namespace screens
