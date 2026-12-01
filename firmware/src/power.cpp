#include "power.h"

#include <LittleFS.h>
#include <WiFi.h>
#include <driver/gpio.h>
#include <driver/rtc_io.h>
#include <driver/usb_serial_jtag.h>
#include <esp_sleep.h>
#include <Preferences.h>

#include "netlog.h"

#define LOG(fmt, ...) netlog::printf("[power] " fmt "\n", ##__VA_ARGS__)

namespace power {

static const uint32_t MAGIC = 0xF4A3E0C1;
static const int BUTTONS[] = {2, 3, 5};  // KEY0 (setup when held), KEY1, KEY2: all wake the frame
static const int PIN_PANEL_POWER = 43;   // EE04 PWR_EN
static const int PANEL_LINES[] = {44, 10, 38, 4, 7, 9};  // EE04 panel CS, DC, RST, BUSY, SCK, MOSI
static const int USB_MV = 4150;          // at or above: on USB (charging or full)
static const int RISE_MV = 40;           // this much above the previous wake: charging

RTC_DATA_ATTR static Rtc g_rtc;
static const char* g_reason = "power-on";
static int g_button = -1;
static bool g_light = false;

Rtc& rtc() { return g_rtc; }

void begin() {
    if (g_rtc.magic != MAGIC) {
        memset(&g_rtc, 0, sizeof g_rtc);
        g_rtc.magic = MAGIC;
        g_rtc.netIndex = -1;
    }
    g_rtc.boots++;
    // pins held low during deep sleep must be released, or the panel cannot power up
    gpio_hold_dis((gpio_num_t)PIN_PANEL_POWER);
    gpio_deep_sleep_hold_dis();
    switch (esp_sleep_get_wakeup_cause()) {
        case ESP_SLEEP_WAKEUP_TIMER:
            g_reason = "timer";
            break;
        case ESP_SLEEP_WAKEUP_EXT1: {
            g_reason = "button";
            uint64_t m = esp_sleep_get_ext1_wakeup_status();
            for (int p : BUTTONS)
                if (m & (1ULL << p)) g_button = p;
            break;
        }
        default:
            g_reason = esp_reset_reason() == ESP_RST_POWERON ? "power-on" : "reset";
    }
}

const char* wakeReason() { return g_reason; }
int wakeButton() { return g_button; }

bool usbHost() { return usb_serial_jtag_is_connected(); }

static bool takeUsbForRestart();

bool onUsb(int restMv) {
#ifdef FORCE_BATTERY
    // test build: run battery mode on the Mac's USB, so the serial log can be read at each wake
    if (restMv > 0) g_rtc.restMv = restMv;
    return false;
#endif
    bool rose = restMv > 0 && g_rtc.restMv > 0 && restMv - g_rtc.restMv >= RISE_MV;
    bool usb = usbHost() || restMv >= USB_MV || rose;
    // full and asleep on a charger: a reading at the top is the full battery, not a reason to
    // stay awake. Cleared once it has clearly drained, or when a real charge starts again.
    if (g_rtc.fullOnCharger) {
        if (rose || restMv < USB_MV - 60) g_rtc.fullOnCharger = false;
        else if (!usbHost() && restMv > 0 && restMv <= g_rtc.fullMv + 15) usb = false;
    }
    // a restart (update, reboot command, crash) does not plug or unplug anything: keep the mode
    // it had. Only wakes from sleep and power-ons decide afresh. An update's restart wipes the
    // sleep state, so the mode is also kept in flash for that one restart (0.6.6).
    bool keptUsb = takeUsbForRestart();
    if (!usb && strcmp(g_reason, "reset") == 0 && (g_rtc.lastUsb || keptUsb)) usb = true;
    if (restMv > 0) g_rtc.restMv = restMv;
    g_rtc.lastUsb = usb;
    return usb;
}

// notCharging: "on USB" was a guess (no computer, below the charger's 4.15 V) and the voltage
// has not risen 8 mV in 20 minutes. A charger lifts it steadily (about +60 mV per 15 min seen
// at 3.9-4.1 V), so this is a battery read after a charge, not a charger (0.6.5).
bool notCharging(int mv) {
    static int base = 0;
    static uint32_t baseAt = 0;
    if (usbHost() || mv <= 0 || mv >= USB_MV) {
        base = 0;
        return false;
    }
    if (!base || mv >= base + 8) {
        base = mv;
        baseAt = millis();
        return false;
    }
    return millis() - baseAt > 20UL * 60 * 1000;
}

// fullOnCharger: at or above 4.15 V on a charger (not a computer) and within 10 mV for 30
// minutes. The charger then only tops up now and then; staying awake with Wi-Fi every 30 s
// would just take that charge back out (seen on 26 Nov). So the frame sleeps, and the server's
// "charged" email (20 minutes at the top) has gone out by then (0.6.6).
bool fullOnCharger(int mv) {
    static int base = 0;
    static uint32_t baseAt = 0;
    if (usbHost() || mv < USB_MV) {
        base = 0;
        return false;
    }
    if (!base || mv > base + 10 || mv < base - 10) {
        base = mv;
        baseAt = millis();
        return false;
    }
    return millis() - baseAt > 30UL * 60 * 1000;
}

void markFull(int mv) {
    g_rtc.fullOnCharger = true;
    g_rtc.fullMv = mv;
    if (mv > 0) g_rtc.restMv = mv;
}

void rememberUsbForRestart(bool usb) {
    Preferences p;
    p.begin("pwr", false);
    p.putBool("usb", usb);
    p.end();
}

// read once at every boot and cleared, so it only ever applies to the restart right after it
static bool takeUsbForRestart() {
    Preferences p;
    p.begin("pwr", false);
    bool usb = p.getBool("usb", false);
    if (p.isKey("usb")) p.remove("usb");
    p.end();
    return usb;
}

void setRestMv(int mv) {
    if (mv > 0) g_rtc.restMv = mv;
}

bool unplugged(int mv) {
    // highest reading over the last ~10 minutes; on USB the battery carries no load, so pulling
    // the cable shows up as an immediate drop (the board now runs from it, Wi-Fi and all)
    static int peak = 0;
    static uint32_t peakAt = 0;
    if (mv <= 0 || usbHost()) return false;
    if (mv >= peak || millis() - peakAt > 10UL * 60 * 1000) {
        peak = mv;
        peakAt = millis();
    }
    return mv < USB_MV && mv < peak - 30;
}

// Replaces Seeed_GFX2's weak gfxIdleWait (see tools/patch_gfx.py): sleep lightly between BUSY
// polls during a refresh. The panel keeps refreshing on its own; GPIOs and RAM are kept.
void gfxIdleWaitImpl(uint16_t ms) {
    if (g_light && ms >= 5) {
        esp_sleep_enable_timer_wakeup((uint64_t)ms * 1000);
        esp_light_sleep_start();
    } else {
        delay(ms);
    }
}

void allowLightSleep(bool on) { g_light = on; }

static void prepareAndSleep(uint64_t us, const char* why, bool buttons = true) {
    g_rtc.lastUsb = false;  // going to sleep means battery mode
    LOG("deep sleep %lus (%s), wake %u, awake %lu ms", (unsigned long)(us / 1000000), why, g_rtc.boots, millis());
    g_rtc.lastAwakeMs = millis();
    WiFi.disconnect(true);
    WiFi.mode(WIFI_OFF);
    LittleFS.end();
    // buttons wake us; leave out any that is held right now, or we would wake at once
    uint64_t mask = 0;
    for (int p : BUTTONS) {
        if (digitalRead(p) == HIGH) mask |= 1ULL << p;
    }
    esp_sleep_disable_wakeup_source(ESP_SLEEP_WAKEUP_ALL);
    if (mask && buttons) esp_sleep_enable_ext1_wakeup(mask, ESP_EXT1_WAKEUP_ANY_LOW);
    esp_sleep_enable_timer_wakeup(us);
    // Panel supply off and held off while asleep. Its control lines are let go first: with
    // the panel unpowered, a line left high (CS and RST usually are after a draw) feeds it
    // through its protection diodes, and gpio_deep_sleep_hold_en() below would freeze every
    // digital pad as it is, keeping them high all night. (0.6.4; before it, frames drew about
    // 1-3 mA asleep.) The TPS22916 has its own pull-down on ON, so the hold is belt and braces.
    for (int p : PANEL_LINES) {
        gpio_hold_dis((gpio_num_t)p);
        pinMode(p, INPUT);  // no pull: nothing drives the unpowered panel
    }
    pinMode(PIN_PANEL_POWER, OUTPUT);
    digitalWrite(PIN_PANEL_POWER, LOW);
    gpio_hold_en((gpio_num_t)PIN_PANEL_POWER);
    gpio_deep_sleep_hold_en();
    Serial.flush();
    esp_deep_sleep_start();
}

void sleepFor(uint32_t seconds, const char* why) {
    if (seconds < 30) seconds = 30;
    prepareAndSleep((uint64_t)seconds * 1000000ULL, why);
    for (;;) {
    }
}

void hibernate(uint32_t seconds, const char* why) {
    prepareAndSleep((uint64_t)seconds * 1000000ULL, why, false);
    for (;;) {
    }
}

void sleepUntil(time_t epoch, const char* why) {
    time_t now = time(nullptr);
    long s = (long)(epoch - now);
    if (s < 30) s = 30;
    if (s > 6 * 3600) s = 6 * 3600;  // never longer than 6 h, whatever the clock says
    struct tm t;
    localtime_r(&epoch, &t);
    char buf[24];
    strftime(buf, sizeof buf, "%H:%M", &t);
    LOG("next check-in %s", buf);
    sleepFor((uint32_t)s, why);
}

}  // namespace power

// the hook Seeed_GFX2's patched gfxWaitForPin calls (C++ linkage, same signature as the weak one)
void gfxIdleWait(uint16_t ms) { power::gfxIdleWaitImpl(ms); }
