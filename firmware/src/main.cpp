// E-ink frame firmware. The same build runs on every frame.
//
// On USB power the frame is always on: it checks in every 30 s and redraws when the picture
// changes. On battery it wakes on the schedule the server sends (default: every hour from 09:00
// to 21:00, every 3 hours at night) or when a button is pressed, checks in once, redraws only if
// the picture changed, and goes back to deep sleep. Wi-Fi setup: hold KEY0 for 10 s, or the
// frame has never been online.
//
// Commands over USB serial (115200) or the network log (nc eink-frame.local 23, always-on only):
// status, refresh, register <name>, unprovision, provision <id> <token> <url>, forget, setup,
// dump (serial only), reboot
#include <Arduino.h>
#include <LittleFS.h>
#include <Seeed_GFX.h>
#include <WiFi.h>

#include "battery.h"
#include "netlog.h"
#include "power.h"
#include "screens.h"
#include "server_link.h"
#include "wifi_setup.h"

#define LOG(fmt, ...) netlog::printf("[main] " fmt "\n", ##__VA_ARGS__)

static const int PIN_KEY0 = 2;  // silkscreen KEY1, right button seen from the back: hold 10 s for setup
static const int PIN_KEY1 = 3;  // silkscreen KEY2 (middle, no cap in the enclosure): check in now
static const int PIN_KEY2 = 5;  // silkscreen KEY3, left button: check in now
static const uint32_t SETUP_HOLD_MS = 10000;
#ifndef OFFLINE_MARK_MS
#define OFFLINE_MARK_MS (60UL * 60 * 1000)  // offline mark after an hour without the server
#endif
static const uint32_t CONNECTED_SCREEN_MS = 60000;
static const int CHARGE_ME_PCT = 5;  // below: "Φόρτισέ με" screen and sleep until charged
static const int LOW_ICON_PCT = 15;  // below: small battery mark on the picture
static const uint32_t WIFI_CAP_MS = 15000;
static const uint32_t CHARGE_LOOK_S = 3600;  // battery empty: look for charging hourly (a few ms, no Wi-Fi)
static const uint32_t BACKOFF_S[] = {5 * 60, 15 * 60, 30 * 60, 60 * 60};

Seeed_GFX display(Seeed_Product::Seeed_ePaper_7INCH3_C);

static bool g_setupRequested = false;
static bool g_offlineMarkShown = false;
static uint32_t g_connectedAt = 0;
static int g_mv = 0, g_pct = 0;
static bool g_usb = true;

// ---------------------------------------------------------------- buttons

static uint32_t g_key0Down = 0;

// True once KEY0 has been held for 10 s. Call often.
static bool key0Held() {
    if (digitalRead(PIN_KEY0) == LOW) {
        if (!g_key0Down) {
            g_key0Down = millis() | 1;
            LOG("KEY0 down, hold %lus for setup mode", SETUP_HOLD_MS / 1000);
        } else if (millis() - g_key0Down >= SETUP_HOLD_MS) {
            if (!g_setupRequested) LOG("KEY0 held %lus: setup mode requested", SETUP_HOLD_MS / 1000);
            g_setupRequested = true;
        }
    } else if (g_key0Down) {
        if (!g_setupRequested) {
            LOG("KEY0 released after %lu ms: refresh", millis() - g_key0Down);
            if (millis() - g_key0Down > 50) serverlink::forceRefresh();  // a short press refreshes (0.6.4)
        }
        g_key0Down = 0;
    }
    return g_setupRequested;
}

static void pollRefreshKeys() {
    static uint32_t downAt = 0;
    bool down = digitalRead(PIN_KEY1) == LOW || digitalRead(PIN_KEY2) == LOW;
    if (down) {
        if (!downAt) downAt = millis() | 1;
    } else if (downAt) {
        if (millis() - downAt > 50) {  // debounce
            LOG("button: check in now");
            serverlink::forceRefresh();
        }
        downAt = 0;
    }
}

// ---------------------------------------------------------------- power info for check-ins

static void readBattery() {
    g_mv = battery::readMillivolts();
    g_pct = battery::percent(g_mv);
}

static void publishPower() {
    serverlink::Power p;
    p.mv = g_mv;
    p.pct = g_pct;
    p.usb = g_usb;
    p.charging = g_usb && g_mv > 0;  // inferred: on USB with a battery fitted
    p.wake = power::wakeReason();
    p.awakeMs = power::rtc().lastAwakeMs;
    p.boots = power::rtc().boots;
    serverlink::setPower(p);
    int marks = 0;
    if (g_mv > 0 && !g_usb && g_pct < LOW_ICON_PCT) marks |= screens::MARK_LOW_BATTERY;
    if (g_offlineMarkShown) marks |= screens::MARK_OFFLINE;
    serverlink::setMarks(marks);
}

// ---------------------------------------------------------------- commands

static void printStatus() {
    wifisetup::Network nets[wifisetup::MAX_NETWORKS];
    int n = wifisetup::loadNetworks(nets);
    LOG("status: %s, wifi %s, ever connected %s, offline %lus", g_usb ? "on USB" : "on battery",
        wifisetup::online() ? WiFi.localIP().toString().c_str() : "down", wifisetup::everConnected() ? "yes" : "no",
        wifisetup::offlineMs() / 1000);
    for (int i = 0; i < n; i++) LOG("  saved %d: %s", i + 1, nets[i].ssid.c_str());
    LOG("  setup AP would be %s / %s", wifisetup::apInfo().ssid.c_str(), wifisetup::apInfo().pass.c_str());
    LOG("  server: %s", serverlink::status().c_str());
    readBattery();
    if (g_mv) LOG("  battery: %d mV, about %d%%; wake #%u (%s)", g_mv, g_pct, power::rtc().boots, power::wakeReason());
    else LOG("  battery: no reading (none fitted?)");
}

static void handleCommand(const String& line) {
    LOG("command: %s", line.startsWith("provision ") ? "provision …" : line.c_str());
    if (line == "status") printStatus();
    else if (line == "refresh") serverlink::forceRefresh();
    else if (line.startsWith("register ")) serverlink::setName(line.substring(9));
    else if (line == "unprovision") serverlink::unprovision();
    else if (line.startsWith("provision ")) {
        String rest = line.substring(10);
        rest.trim();
        int a = rest.indexOf(' '), b = rest.lastIndexOf(' ');
        if (a > 0 && b > a) serverlink::provision(rest.substring(0, a), rest.substring(a + 1, b), rest.substring(b + 1));
        else LOG("usage: provision <id> <token> <https://server>");
    } else if (line == "forget") wifisetup::forgetAll();
    else if (line == "setup") g_setupRequested = true;
    else if (line == "dump") screens::dumpFrameBuffer();
    else if (line == "reboot") ESP.restart();
#ifdef FORCE_BATTERY
    else if (line.startsWith("fakebat ")) {
        power::rtc().fakeMv = line.substring(8).toInt();
        LOG("test: battery now reads %d mV (0 = real)", power::rtc().fakeMv);
    }
#endif
    else LOG("unknown command (status, refresh, register <name>, unprovision, provision, forget, setup, dump, reboot)");
}

static void pollCommands() { netlog::loop(handleCommand); }

// ---------------------------------------------------------------- Wi-Fi setup

static void runSetup() {
    g_setupRequested = false;
    g_key0Down = 0;
    const auto& ap = wifisetup::apInfo();
    for (;;) {
        String ssid, name, email;
        wifisetup::PortalHooks hooks;
        hooks.drawSetupScreen = [&]() {
            if (screens::shown() == screens::Shown::Setup) {
                LOG("setup screen already showing, not redrawing");
                return;
            }
            screens::drawSetup(ap.ssid, ap.pass, ap.qrPayload);
        };
        hooks.tick = pollCommands;
        hooks.askName = true;  // name and owner email, pre-filled with the current values
        hooks.suggestedName = serverlink::deviceName();
        hooks.suggestedEmail = serverlink::ownerEmail();
        hooks.frameName = &name;
        hooks.ownerEmail = &email;
        auto r = wifisetup::runPortal(hooks, ssid);
        if (r == wifisetup::PortalResult::Connected) {
            serverlink::setPortal(name, email);
            String note;
            if (!serverlink::provisioned()) {
                String st = serverlink::enrollNow();  // ask to join before drawing, so the screen can say
                if (st != "active") note = serverlink::deviceName() + " is waiting to be accepted";
            }
            screens::drawConnected(ssid, note);
            g_connectedAt = millis();
            break;
        }
        if (wifisetup::connectSaved()) break;
        if (wifisetup::everConnected()) {
            LOG("saved networks unreachable, continuing offline");
            break;
        }
        LOG("still no network that ever worked: back to setup");
    }
    wifisetup::linkBegin();
    LOG("normal operation");
}

// ---------------------------------------------------------------- battery: one wake

[[noreturn]] static void batteryWake() {
    power::Rtc& rtc = power::rtc();
    screens::attach(display);  // the panel only starts if this wake draws something

    // nearly empty: tell the server once, put up "Φόρτισέ με / Charge me", then the deepest
    // sleep; every hour a quick look (no Wi-Fi) whether it is being charged
    if (g_mv > 0 && g_pct < CHARGE_ME_PCT) {
        if (!rtc.chargeScreen) {
            if (wifisetup::connectFast(WIFI_CAP_MS, rtc.bssid, &rtc.channel, &rtc.netIndex) && serverlink::provisioned())
                serverlink::checkinOnly();
            serverlink::bootCheckBeforeSleep();
            WiFi.disconnect(true);
            WiFi.mode(WIFI_OFF);
            power::allowLightSleep(true);
            screens::drawChargeMe(g_pct);
            power::allowLightSleep(false);
            rtc.chargeScreen = true;
        }
        power::hibernate(CHARGE_LOOK_S, "battery empty, until charged");
    }
    if (rtc.chargeScreen) {
        rtc.chargeScreen = false;  // charged again: the next check-in puts the picture back
        serverlink::screenChanged();
    }

    // buttons: KEY0 held 10 s = Wi-Fi setup; any other press = check in now
    if (power::wakeButton() == PIN_KEY0) {
        while (digitalRead(PIN_KEY0) == LOW && !key0Held()) delay(20);
        if (!g_setupRequested) serverlink::forceRefresh();  // let go early: a refresh, like KEY2
    } else if (power::wakeButton() >= 0) {
        serverlink::forceRefresh();
    }
    if (g_setupRequested) {
        LOG("setup on battery");
        screens::begin(display);
        runSetup();  // Wi-Fi is up afterwards
    } else if (!wifisetup::connectFast(WIFI_CAP_MS, rtc.bssid, &rtc.channel, &rtc.netIndex)) {
        uint32_t s = BACKOFF_S[std::min<int>(rtc.backoff, 3)];
        rtc.backoff++;
        serverlink::bootCheckBeforeSleep();
        power::sleepFor(s, "no Wi-Fi");
    }

    if (!serverlink::provisioned()) {
        serverlink::enrollNow();
        if (!serverlink::provisioned()) {
            serverlink::bootCheckBeforeSleep();
            power::sleepFor(30 * 60, "waiting to be accepted");
        }
    }
    bool ok = serverlink::batteryCycle();
    serverlink::bootCheckBeforeSleep();
    if (!ok) {
        uint32_t s = BACKOFF_S[std::min<int>(rtc.backoff, 3)];
        rtc.backoff++;
        power::sleepFor(s, "server not reached");
    }
    rtc.backoff = 0;
    time_t next = serverlink::nextCheckAt();
    if (next <= 0) next = time(nullptr) + 3600;
    rtc.nextCheckAt = next;
    power::sleepUntil(next, "scheduled");
}

// ---------------------------------------------------------------- setup / loop

void setup() {
    power::begin();
    Serial.begin(115200);
    Serial.setTxTimeoutMs(0);
    setenv("TZ", "EET-2EEST,M3.5.0/3,M10.5.0/4", 1);  // lost in deep sleep; only for log times
    tzset();
    pinMode(PIN_KEY0, INPUT);
    pinMode(PIN_KEY1, INPUT);
    pinMode(PIN_KEY2, INPUT);

#ifdef FORCE_BATTERY
    // test build: 3 s to type a command (e.g. fakebat 3650) before the wake goes on
    for (uint32_t t0 = millis(); millis() - t0 < 3000;) {
        pollCommands();
        delay(20);
    }
#endif
    readBattery();  // at rest, before Wi-Fi: the comparison with the last wake depends on it
    g_usb = power::onUsb(g_mv);
    if (g_usb && power::usbHost()) delay(1500);  // a computer is listening: let it catch the start
    LOG("boot: wake #%u by %s, battery %d mV (%d%%), %s", power::rtc().boots, power::wakeReason(), g_mv, g_pct,
        g_usb ? "on USB" : "on battery");
#ifdef CRASH_AT_BOOT
    LOG("CRASH_AT_BOOT build: crashing on purpose to test the rollback");
    delay(500);
    abort();
#endif

    if (!LittleFS.begin(true)) LOG("LittleFS mount failed");
    serverlink::begin();
    publishPower();

    if (!g_usb && wifisetup::everConnected()) batteryWake();  // does not return

    // charging after "charge me": the server's picture goes back up
    if (g_usb && power::rtc().chargeScreen) {
        power::rtc().chargeScreen = false;
        serverlink::screenChanged();
    }

    // always on (USB), or a brand-new frame that still needs its Wi-Fi setup
    screens::begin(display);
    serverlink::loadCurrent();
    if (digitalRead(PIN_KEY0) == LOW) {
        LOG("KEY0 held at boot");
        while (digitalRead(PIN_KEY0) == LOW && !key0Held()) delay(20);
    }
    if (g_setupRequested) {
        runSetup();
    } else if (wifisetup::connectSaved([]() { return key0Held(); })) {
        wifisetup::linkBegin();
    } else if (g_setupRequested || !wifisetup::everConnected()) {
        LOG("%s", g_setupRequested ? "setup requested" : "no network has ever connected: setup");
        runSetup();
    } else {
        LOG("saved networks unreachable; keeping the picture and retrying");
        wifisetup::linkBegin();
    }
}

void loop() {
    pollCommands();
    pollRefreshKeys();
    serverlink::bootCheck(wifisetup::online());
    if (key0Held()) {
        runSetup();
        return;
    }
    wifisetup::linkLoop([]() { pollCommands(); return key0Held(); });

    // once a minute: battery reading for the check-ins, and whether the cable was pulled
    static uint32_t lastPower = 0;
    if (millis() - lastPower > 60000) {
        lastPower = millis();
        readBattery();
        // a frame set up on battery (never on USB) is awake only for the setup: once accepted
        // and the server's picture is up, it sleeps like any battery wake. Before 0.6.2 it
        // stayed always-on until a restart.
        bool setUpOnBattery = !g_usb && g_mv > 0 && !power::usbHost() && screens::shown() == screens::Shown::Picture;
        bool stale = g_usb && power::notCharging(g_mv);
        bool full = g_usb && power::fullOnCharger(g_mv);
        if ((power::unplugged(g_mv) || stale || full || setUpOnBattery) && serverlink::provisioned()) {
            LOG("%s (battery %d mV): switching to battery mode",
                setUpOnBattery ? "set up on battery" : stale ? "not charging after all" : full ? "full on the charger" : "USB unplugged", g_mv);
            if (full) power::markFull(g_mv);
            // the next wake compares with this reading, not with the one from before the charge:
            // otherwise a full battery looks like a charger plugged in (0.6.5)
            power::setRestMv(g_mv);
            g_usb = false;
            publishPower();
            serverlink::reportNow();  // so the panel stops showing "charging" at once (0.6.4)
            time_t next = serverlink::nextCheckAt();
            serverlink::sessionClose();
            power::sleepUntil(next > time(nullptr) ? next : time(nullptr) + 3600, "unplugged");
        }
        publishPower();
    }
    serverlink::loop();

    // a setup or connected screen is up: once accepted, the server's picture replaces it
    if (serverlink::provisioned() &&
        ((screens::shown() == screens::Shown::Connected && millis() - g_connectedAt > CONNECTED_SCREEN_MS) ||
         screens::shown() == screens::Shown::Setup || screens::shown() == screens::Shown::Message)) {
        static uint32_t asked = 0;
        if (millis() - asked > 60000) {
            asked = millis();
            serverlink::screenChanged();
            serverlink::forceRefresh();
        }
    }

    // offline mark after an hour without the server; removed once it answers
    if (serverlink::provisioned() && screens::shown() == screens::Shown::Picture) {
        uint32_t quiet = serverlink::sinceContactMs();
        bool want = quiet > OFFLINE_MARK_MS;
        if (want != g_offlineMarkShown && (want || quiet < 60000)) {
            LOG("%s", want ? "an hour without the server: adding the offline mark" : "server reachable again: removing the offline mark");
            g_offlineMarkShown = want;
            publishPower();
            if (want) screens::drawPicture("/current.bin", screens::MARK_OFFLINE);  // offline: no poll will draw it
        }
    }
    delay(20);
}
