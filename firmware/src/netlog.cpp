#include "netlog.h"

#include <ArduinoOTA.h>
#include <WiFi.h>
#include <stdarg.h>

#ifndef OTA_PASSWORD
#error "OTA_PASSWORD is not set: copy secrets.ini.example to secrets.ini"
#endif

namespace netlog {

static WiFiServer g_server(23);
static WiFiClient g_client;
static bool g_started = false;

void printf(const char* fmt, ...) {
    char buf[384];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(buf, sizeof buf, fmt, ap);
    va_end(ap);
    if (n <= 0) return;
    size_t len = std::min<size_t>(n, sizeof buf - 1);
    Serial.write((const uint8_t*)buf, len);
    if (g_client && g_client.connected()) g_client.write((const uint8_t*)buf, len);
}

static void startNetwork() {
    g_server.begin();
    g_server.setNoDelay(true);

    ArduinoOTA.setHostname("eink-frame");
    ArduinoOTA.setPassword(OTA_PASSWORD);
    ArduinoOTA.onStart([]() { LOGT("ota", "update started (%s)", ArduinoOTA.getCommand() == U_FLASH ? "firmware" : "filesystem"); });
    ArduinoOTA.onEnd([]() { LOGT("ota", "update done, restarting"); });
    ArduinoOTA.onProgress([](unsigned done, unsigned total) {
        static unsigned last = 0;
        unsigned pct = total ? done * 100 / total : 0;
        if (pct / 25 != last / 25) LOGT("ota", "%u%%", pct);
        last = pct;
    });
    ArduinoOTA.onError([](ota_error_t e) { LOGT("ota", "error %u", (unsigned)e); });
    ArduinoOTA.begin();  // also announces eink-frame.local over mDNS
    LOGT("net", "log on tcp://%s:23 (eink-frame.local), OTA ready", WiFi.localIP().toString().c_str());
}

static void pollLines(Stream& s, String& line, const CommandFn& onCommand) {
    while (s.available()) {
        char c = s.read();
        if (c == '\n' || c == '\r') {
            line.trim();
            if (line.length() && onCommand) onCommand(line);
            line = "";
        } else if (line.length() < 200) {
            line += c;
        }
    }
}

void loop(CommandFn onCommand) {
    static String serialLine, tcpLine;
    pollLines(Serial, serialLine, onCommand);

    if (!g_started && WiFi.status() == WL_CONNECTED) {
        startNetwork();
        g_started = true;
    }
    if (!g_started) return;

    ArduinoOTA.handle();
    WiFiClient c = g_server.accept();
    if (c) {
        if (g_client) g_client.stop();
        g_client = c;
        g_client.setNoDelay(true);
        LOGT("net", "log client %s connected", g_client.remoteIP().toString().c_str());
    }
    if (g_client && g_client.connected()) pollLines(g_client, tcpLine, onCommand);
}

}  // namespace netlog
