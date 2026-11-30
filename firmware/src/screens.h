// Everything drawn on the e-ink panel. Each call is one full refresh (about 30 s).
#pragma once
#include <Arduino.h>

class Seeed_GFX;

namespace screens {

enum class Shown { Unknown, Setup, Connected, Picture, Message };

bool begin(Seeed_GFX& display);
void attach(Seeed_GFX& display);  // like begin, but the panel starts at the first draw
Shown shown();
bool ready();  // false while the panel does not answer (e.g. not connected)
const char* panelState();  // "ok", "not connected" or "unknown" (not tried yet this wake)

void drawSetup(const String& apSsid, const String& apPass, const String& qrPayload);
// note: an optional second line, e.g. "Waiting to be accepted"
void drawConnected(const String& ssid, const String& note = "");
// Shows a picture file from LittleFS, optionally with the small offline mark in a corner.
// Marks drawn on top of a picture (bit flags)
enum : int { MARK_NONE = 0, MARK_OFFLINE = 1, MARK_LOW_BATTERY = 2 };
bool drawPicture(const String& path, int marks);
// Draws an 800x480 4 bpp frame from memory (192000 bytes).
bool drawFrame(const uint8_t* data, int marks);
// Battery nearly empty: "Φόρτισέ με / Charge me". Stays up until the frame is charged.
void drawChargeMe(int pct);
// Loads a picture file into the frame buffer without redrawing (the panel already shows it).
bool loadPicture(const String& path);
void drawMessage(const char* title, const char* line);

// Streams the current frame buffer over serial (for checking a screen without looking at it).
void dumpFrameBuffer();

}  // namespace screens
