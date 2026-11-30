// Log to USB serial and, once online, to a TCP client on port 23 (nc eink-frame.local 23).
// Lines typed into either one are handed to the command handler.
// Also runs ArduinoOTA so new firmware can be flashed over Wi-Fi (pio run -e ota -t upload).
#pragma once
#include <Arduino.h>
#include <functional>

namespace netlog {

void printf(const char* fmt, ...) __attribute__((format(printf, 1, 2)));

using CommandFn = std::function<void(const String&)>;
// Call often. Starts the TCP log and OTA once Wi-Fi is up, and polls serial and TCP for commands.
void loop(CommandFn onCommand);

}  // namespace netlog

#define LOGT(tag, fmt, ...) netlog::printf("[" tag "] " fmt "\n", ##__VA_ARGS__)
