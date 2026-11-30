// Wi-Fi: saved networks, first-time setup portal, and the connection monitor.
#pragma once
#include <Arduino.h>
#include <functional>

namespace wifisetup {

static const int MAX_NETWORKS = 3;

struct Network {
    String ssid;
    String pass;
};

// Saved networks live in NVS (Preferences "wifi"), most recently successful first.
int loadNetworks(Network out[MAX_NETWORKS]);
bool everConnected();  // true once any network has connected successfully
void forgetAll();      // clears saved networks and the "ever connected" flag

// Setup access point for this boot: "Frame-Setup-XXXX" and a random 8-character password.
struct ApInfo {
    String ssid;
    String pass;
    String qrPayload;  // WIFI:T:WPA;S:...;P:...;;
};
const ApInfo& apInfo();

using AbortFn = std::function<bool()>;

// Battery wakes: reconnect to the cached access point first, all within capMs. The cache is
// updated on success (bssid[6], channel, netIndex live in RTC memory).
bool connectFast(uint32_t capMs, uint8_t* bssid, int32_t* channel, int32_t* netIndex);

// Tries the saved networks in order, about 15 s each. True when connected.
bool connectSaved(AbortFn abort = nullptr);

enum class PortalResult { Connected, TimedOut };

struct PortalHooks {
    std::function<void()> drawSetupScreen;  // called once, after the scan and before the AP starts
    std::function<void()> tick;             // called on every loop pass (serial commands etc.)
    bool askName = false;                   // show "Name this frame" (frames not yet accepted)
    String suggestedName;                   // pre-filled in that field
    String* frameName = nullptr;            // receives the name typed there
    String suggestedEmail;                  // owner email, pre-filled
    String* ownerEmail = nullptr;           // receives the email typed there
};

// Runs the setup portal until a phone gets the frame online (the AP is then stopped and the
// frame stays connected in STA mode) or 15 minutes pass with no phone connected to the AP.
PortalResult runPortal(const PortalHooks& hooks, String& connectedSsid);

// Normal operation: keeps the connection up with backoff. Never enters setup.
void linkBegin();
void linkLoop(AbortFn abort = nullptr);
bool online();
uint32_t offlineMs();  // 0 while online

const char* reasonName(uint8_t reason);

}  // namespace wifisetup
