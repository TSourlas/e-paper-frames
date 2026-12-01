// Power: USB or battery, wake reasons, deep sleep, and what survives deep sleep (RTC memory).
//
// The EE04 gives the ESP32 no USB-power or charger signal (the SY6974B charger's I2C and the
// VBUS sense are not wired to a GPIO), so "on USB / charging" is inferred from the battery
// voltage: at or above 4.15 V, or clearly higher than at the previous wake; or a computer is
// attached to the USB port.
#pragma once
#include <Arduino.h>
#include <time.h>

namespace power {

// Kept in RTC memory across deep sleep (lost on power-off or reset).
struct Rtc {
    uint32_t magic;
    uint32_t boots;          // wakes since power-on
    int32_t restMv;          // battery at the start of the previous wake (before Wi-Fi)
    uint8_t bssid[6];        // Wi-Fi fast reconnect: last access point and channel
    int32_t channel;
    int32_t netIndex;        // which saved network
    uint8_t backoff;         // failed check-ins in a row
    bool chargeScreen;       // the "charge me" screen is up
    bool lowIcon;            // the low-battery mark is drawn on the picture
    uint32_t lastAwakeMs;    // how long the previous wake lasted
    int64_t lastDrawEpoch;   // last automatic redraw (3-minute rule)
    int64_t nextCheckAt;     // what the server said last time
    int32_t fakeMv;          // test builds only: pretend the battery reads this (0 = real)
    bool lastUsb;            // power mode at the end of the previous run
    bool fullOnCharger;      // went to sleep full on a charger: keep sleeping there (0.6.6)
    int32_t fullMv;          // the reading it was full at
};

Rtc& rtc();

void begin();                // at boot: count wakes, release pin holds, note the wake reason
const char* wakeReason();    // timer, button, power-on, reset
int wakeButton();            // GPIO that woke us (2, 3 or 5), or -1
bool usbHost();              // a computer is attached to the USB port
bool onUsb(int restMv);
bool notCharging(int mv);    // on "USB" but the voltage stopped rising below 4.15 V: a battery
void setRestMv(int mv);
bool fullOnCharger(int mv);  // on a charger, at the top and steady for 30 min: full
void markFull(int mv);       // going to sleep full on the charger
void rememberUsbForRestart(bool usb);  // an update restarts the board and wipes the sleep state      // the reading the next wake compares against (after a charge)      // see the top of this file; restMv measured before Wi-Fi

// Always-on mode: call about once a minute; true once the USB cable seems to be unplugged
// (the voltage drops under load and stays below 4.15 V).
bool unplugged(int mv);

void allowLightSleep(bool on);  // light-sleep while waiting on the panel (battery, Wi-Fi off)

[[noreturn]] void sleepUntil(time_t epoch, const char* why);
[[noreturn]] void sleepFor(uint32_t seconds, const char* why);
// Battery empty: the deepest sleep the board allows. No button or other wake source, only a
// timer to look for charging (the EE04 cannot sense USB, and the charger's ship mode needs
// I2C lines that are not wired to the ESP32).
[[noreturn]] void hibernate(uint32_t seconds, const char* why);

}  // namespace power
