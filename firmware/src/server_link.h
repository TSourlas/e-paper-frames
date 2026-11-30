// Talks to the frames server (server_url in secrets.ini): polls for what to show,
// downloads and verifies the picture, draws it, reports back, and updates the firmware.
//
// Frames join by themselves: each makes its own token, sends it with its MAC and the name
// typed on the setup page to /v1/enroll, and waits until someone accepts it on the admin
// dashboard. (Fallback: provision <id> <token> <server url> over serial or the network log.)
#pragma once
#include <Arduino.h>

namespace serverlink {

bool provisioned();                     // accepted by the server: gets pictures
String state();                         // unregistered, pending, active, rejected
String enrollNow();                     // ask to join (or check); returns the state
void setName(const String& name);       // the name typed on the setup page
String deviceName();
void provision(const String& id, const String& token, const String& url);
void unprovision();

// At boot: loads the last shown picture into the frame buffer (no redraw) and checks
// whether this firmware still has to prove itself after an update.
void begin();
void loadCurrent();  // always-on boot: last picture into memory, no redraw

// Call often while online. Polls every 30 s (backing off on errors), draws new pictures
// at most every 3 minutes, and installs firmware updates.
void loop();

// What the frame reports about its power with every check-in (main fills it in).
struct Power {
    int mv = 0, pct = 0;
    bool usb = false, charging = false;
    const char* wake = "";
    uint32_t awakeMs = 0, boots = 0;
};
void setPower(const Power& p);
void setMarks(int marks);              // screens::MARK_* to draw on the picture
void setPortal(const String& name, const String& email);  // from the setup page; sent at the next check-in
String ownerEmail();

// On battery: one check-in (and a picture if there is a new one, Wi-Fi off while drawing).
// False if the server could not be reached. Then sleep until nextCheckAt().
bool batteryCycle();
time_t nextCheckAt();
bool checkinOnly();  // report only (battery empty)
void bootCheckBeforeSleep();
void sessionClose();

void reportNow();      // send the battery and power state now (unplugged, going to sleep)
void forceRefresh();   // KEY1: poll now and redraw even if nothing changed
void screenChanged();  // something else (setup, connected screen) was drawn: redraw on next poll

uint32_t sinceContactMs();  // since the server last answered; 0 before the first contact
String status();

// Rollback guard: a freshly updated firmware must reach the server (or Wi-Fi, if not
// provisioned) within 5 minutes, or the previous one comes back.
void bootCheck(bool online);

}  // namespace serverlink
