// Battery voltage on the EE04 (schematic V1.2, "BAT ADC DETE"): VBAT goes through a load switch
// (TPS22916, enabled by ADC_EN = GPIO6) into a 10k/10k 1% divider read on BAT_ADC = A0 = GPIO1.
// The switch is only on while measuring, so the divider does not drain the battery.
#pragma once
#include <Arduino.h>

namespace battery {

int readMillivolts();       // 0 if the reading makes no sense (no battery fitted)
int percent(int millivolts); // LiPo estimate; reads high while charging on USB

}  // namespace battery
