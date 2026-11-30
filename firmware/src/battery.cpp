#include "battery.h"

#include "power.h"

namespace battery {

static const int PIN_ADC = 1;     // A0, BAT_ADC
static const int PIN_ENABLE = 6;  // A5, ADC_EN (active high, 100k pull-down on the board)

int readMillivolts() {
#ifdef FORCE_BATTERY
    if (power::rtc().fakeMv > 0) return power::rtc().fakeMv;  // test build: simulated battery
#endif
    pinMode(PIN_ENABLE, OUTPUT);
    digitalWrite(PIN_ENABLE, HIGH);
    delay(10);  // let the divider and its 100 nF settle (Seeed's tip, and a few time constants)
    analogSetPinAttenuation(PIN_ADC, ADC_11db);
    uint32_t sum = 0;
    for (int i = 0; i < 16; i++) sum += analogReadMilliVolts(PIN_ADC);  // factory-calibrated
    digitalWrite(PIN_ENABLE, LOW);
    int mv = (int)(sum / 16) * 2;  // 10k/10k divider
    return (mv < 2500 || mv > 4500) ? 0 : mv;
}

// Typical single-cell LiPo resting voltage vs charge left. Under Wi-Fi load the voltage sags a
// little, so this reads a few percent low while transmitting; good enough for "charge me soon".
int percent(int mv) {
    // 0.6.4: a full cell rests at about 4.15-4.17 V; 4.20 V is only the charger's level while
    // charging, so the top step moved down and a full frame shows 100 %, not 95 %.
    static const int table[][2] = {{4160, 100}, {4120, 95}, {4090, 90}, {4060, 85}, {4020, 80}, {3980, 75},
                                   {3950, 70},  {3910, 65}, {3870, 60}, {3850, 55}, {3840, 50}, {3820, 45},
                                   {3800, 40},  {3790, 35}, {3770, 30}, {3750, 25}, {3730, 20}, {3710, 15},
                                   {3690, 10},  {3610, 5},  {3300, 0}};
    if (mv <= 0) return 0;
    if (mv >= table[0][0]) return 100;
    for (size_t i = 1; i < sizeof table / sizeof table[0]; i++) {
        if (mv >= table[i][0]) {
            int v0 = table[i][0], p0 = table[i][1], v1 = table[i - 1][0], p1 = table[i - 1][1];
            return p0 + (mv - v0) * (p1 - p0) / (v1 - v0);
        }
    }
    return 0;
}

}  // namespace battery
