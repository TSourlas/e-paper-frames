#include "wifi_setup.h"

#include <DNSServer.h>
#include <Preferences.h>
#include <WebServer.h>
#include <WiFi.h>
#include <esp_mac.h>
#include <esp_random.h>
#include <esp_wifi.h>

#include <algorithm>
#include <vector>

#include "netlog.h"
#include "portal_page.h"

#define LOG(tag, fmt, ...) netlog::printf("[%s] " fmt "\n", tag, ##__VA_ARGS__)

namespace wifisetup {

static const uint32_t CONNECT_TIMEOUT_MS = 15000;
static const uint32_t PORTAL_IDLE_MS = 15UL * 60 * 1000;  // no phone on the AP for this long
static const uint32_t PORTAL_LINGER_MS = 10000;           // keep the AP up after success so the phone sees it
static const IPAddress AP_IP(192, 168, 4, 1);

// ---------------------------------------------------------------- events

static volatile uint8_t g_lastReason = 0;      // last STA disconnect reason
static volatile uint32_t g_disconnects = 0;    // counts STA disconnect events

static bool isAuthFailure(uint8_t r) {
    return r == WIFI_REASON_AUTH_FAIL || r == WIFI_REASON_4WAY_HANDSHAKE_TIMEOUT ||
           r == WIFI_REASON_HANDSHAKE_TIMEOUT || r == WIFI_REASON_AUTH_EXPIRE ||
           r == WIFI_REASON_MIC_FAILURE || r == WIFI_REASON_CONNECTION_FAIL;
}

const char* reasonName(uint8_t r) {
    switch (r) {
        case WIFI_REASON_AUTH_EXPIRE: return "auth expired";
        case WIFI_REASON_AUTH_LEAVE: return "auth leave";
        case WIFI_REASON_ASSOC_LEAVE: return "assoc leave";
        case WIFI_REASON_4WAY_HANDSHAKE_TIMEOUT: return "4-way handshake timeout (wrong password?)";
        case WIFI_REASON_MIC_FAILURE: return "MIC failure";
        case WIFI_REASON_BEACON_TIMEOUT: return "beacon timeout (AP gone)";
        case WIFI_REASON_NO_AP_FOUND: return "no AP found";
        case WIFI_REASON_AUTH_FAIL: return "auth fail (wrong password?)";
        case WIFI_REASON_ASSOC_FAIL: return "assoc fail";
        case WIFI_REASON_HANDSHAKE_TIMEOUT: return "handshake timeout (wrong password?)";
        case WIFI_REASON_CONNECTION_FAIL: return "connection fail";
        default: return "other";
    }
}

static void onWifiEvent(arduino_event_id_t ev, arduino_event_info_t info) {
    switch (ev) {
        case ARDUINO_EVENT_WIFI_STA_CONNECTED:
            LOG("wifi", "associated with %.*s, channel %u", info.wifi_sta_connected.ssid_len,
                (const char*)info.wifi_sta_connected.ssid, info.wifi_sta_connected.channel);
            break;
        case ARDUINO_EVENT_WIFI_STA_GOT_IP:
            LOG("wifi", "got IP %s", IPAddress(info.got_ip.ip_info.ip.addr).toString().c_str());
            break;
        case ARDUINO_EVENT_WIFI_STA_DISCONNECTED:
            g_lastReason = info.wifi_sta_disconnected.reason;
            g_disconnects++;
            LOG("wifi", "disconnected, reason %u: %s", g_lastReason, reasonName(g_lastReason));
            break;
        case ARDUINO_EVENT_WIFI_AP_STACONNECTED:
            LOG("ap", "phone joined (%u on the AP)", WiFi.softAPgetStationNum());
            break;
        case ARDUINO_EVENT_WIFI_AP_STADISCONNECTED:
            LOG("ap", "phone left (%u on the AP)", WiFi.softAPgetStationNum());
            break;
        default:
            break;
    }
}

// Greece and the rest of the EU use channels 1-13. The ESP32's default ("01", world) stops
// at 11, so an AP on channel 12 or 13 could neither be joined nor copied for the setup AP.
#ifndef WIFI_COUNTRY
#define WIFI_COUNTRY "GR"
#endif

static void applyCountry() {
    static bool done = false;
    if (done) return;
    esp_err_t e = esp_wifi_set_country_code(WIFI_COUNTRY, false);
    LOG("wifi", "country %s: %s", WIFI_COUNTRY, e == ESP_OK ? "ok" : esp_err_to_name(e));
    done = e == ESP_OK;
}

static void wifiInit() {
    static bool done = false;
    if (done) return;
    done = true;
    WiFi.persistent(false);  // we keep our own list in NVS
    WiFi.onEvent(onWifiEvent);
    WiFi.setHostname("eink-frame");
}

// ---------------------------------------------------------------- saved networks

int loadNetworks(Network out[MAX_NETWORKS]) {
    Preferences p;
    p.begin("wifi", false);  // read-write so a fresh NVS does not log an error
    int n = std::min<int>(p.getUChar("n", 0), MAX_NETWORKS);
    for (int i = 0; i < n; i++) {
        out[i].ssid = p.getString(("s" + String(i)).c_str(), "");
        out[i].pass = p.getString(("p" + String(i)).c_str(), "");
    }
    p.end();
    return n;
}

static void storeNetworks(const Network* nets, int n) {
    Preferences p;
    p.begin("wifi", false);
    for (int i = 0; i < MAX_NETWORKS; i++) {
        String ks = "s" + String(i), kp = "p" + String(i);
        if (i < n) {
            p.putString(ks.c_str(), nets[i].ssid);
            p.putString(kp.c_str(), nets[i].pass);
        } else {
            if (p.isKey(ks.c_str())) p.remove(ks.c_str());
            if (p.isKey(kp.c_str())) p.remove(kp.c_str());
        }
    }
    p.putUChar("n", n);
    p.end();
}

// Moves (or adds) a network to the front of the list and marks "ever connected".
static void rememberSuccess(const String& ssid, const String& pass) {
    Network nets[MAX_NETWORKS];
    int n = loadNetworks(nets);
    bool unchanged = n > 0 && nets[0].ssid == ssid && nets[0].pass == pass;
    if (!unchanged) {
        Network out[MAX_NETWORKS];
        int m = 0;
        out[m++] = {ssid, pass};
        for (int i = 0; i < n && m < MAX_NETWORKS; i++)
            if (nets[i].ssid != ssid) out[m++] = nets[i];
        storeNetworks(out, m);
        LOG("nvs", "saved networks (%d):", m);
        for (int i = 0; i < m; i++) LOG("nvs", "  %d. %s", i + 1, out[i].ssid.c_str());
    }
    Preferences p;
    p.begin("wifi", false);
    if (!p.getBool("ever", false)) {
        p.putBool("ever", true);
        LOG("nvs", "first successful connection recorded");
    }
    p.end();
}

bool everConnected() {
    Preferences p;
    p.begin("wifi", false);  // read-write so a fresh NVS does not log an error
    bool ever = p.getBool("ever", false);
    p.end();
    return ever;
}

void forgetAll() {
    Preferences p;
    p.begin("wifi", false);
    p.clear();
    p.end();
    LOG("nvs", "forgot all networks");
}

// ---------------------------------------------------------------- AP identity

const ApInfo& apInfo() {
    static ApInfo info;
    if (info.ssid.isEmpty()) {
        uint8_t mac[6];
        esp_read_mac(mac, ESP_MAC_WIFI_SOFTAP);
        char ssid[24];
        snprintf(ssid, sizeof ssid, "Frame-Setup-%02X%02X", mac[4], mac[5]);
        // no 0/o, 1/l/i: easy to read off the screen and type
        static const char alphabet[] = "abcdefghjkmnpqrstuvwxyz23456789";
        char pass[9];
        for (int i = 0; i < 8; i++) pass[i] = alphabet[esp_random() % (sizeof alphabet - 1)];
        pass[8] = 0;
        info.ssid = ssid;
        info.pass = pass;
        info.qrPayload = "WIFI:T:WPA;S:" + info.ssid + ";P:" + info.pass + ";;";
    }
    return info;
}

// ---------------------------------------------------------------- connecting

enum class Outcome { Connected, AuthFailed, NotFound, TimedOut, Aborted };

// Starts WiFi.begin and waits. Works in STA and AP+STA mode.
static Outcome tryConnect(const String& ssid, const String& pass, uint32_t timeoutMs, AbortFn abort) {
    g_lastReason = 0;
    uint32_t startDisc = g_disconnects;
    WiFi.begin(ssid.c_str(), pass.c_str());
    uint32_t t0 = millis();
    int retries = 0;
    while (millis() - t0 < timeoutMs) {
        if (WiFi.status() == WL_CONNECTED) return Outcome::Connected;
        if (abort && abort()) {
            WiFi.disconnect();
            return Outcome::Aborted;
        }
        if (g_disconnects != startDisc) {
            uint8_t r = g_lastReason;
            startDisc = g_disconnects;
            if (isAuthFailure(r)) {
                WiFi.disconnect();
                return Outcome::AuthFailed;
            }
            // not found or a transient failure: try again until the timeout
            if (retries++ < 3) {
                delay(500);
                WiFi.begin(ssid.c_str(), pass.c_str());
            } else {
                WiFi.disconnect();
                return r == WIFI_REASON_NO_AP_FOUND ? Outcome::NotFound : Outcome::TimedOut;
            }
        }
        delay(50);
    }
    WiFi.disconnect();
    return g_lastReason == WIFI_REASON_NO_AP_FOUND ? Outcome::NotFound : Outcome::TimedOut;
}

static const char* outcomeName(Outcome o) {
    switch (o) {
        case Outcome::Connected: return "connected";
        case Outcome::AuthFailed: return "wrong password";
        case Outcome::NotFound: return "network not found";
        case Outcome::TimedOut: return "timed out";
        default: return "aborted";
    }
}

// Battery wakes: the access point and channel from the previous wake first (skips the scan,
// usually well under 2 s), then the saved networks the normal way, all within capMs.
bool connectFast(uint32_t capMs, uint8_t* bssid, int32_t* channel, int32_t* netIndex) {
    wifiInit();
    Network nets[MAX_NETWORKS];
    int n = loadNetworks(nets);
    if (n == 0) return false;
    WiFi.setAutoReconnect(false);
    if (WiFi.getMode() != WIFI_STA) WiFi.mode(WIFI_STA);
    applyCountry();
    uint32_t t0 = millis();
    auto remaining = [&]() -> uint32_t { return millis() - t0 >= capMs ? 0 : capMs - (millis() - t0); };
    auto remember = [&](int i) {
        memcpy(bssid, WiFi.BSSID(), 6);
        *channel = WiFi.channel();
        *netIndex = i;
        LOG("wifi", "online in %lu ms: %s, ch %d, RSSI %d dBm, IP %s", millis() - t0, nets[i].ssid.c_str(), (int)*channel,
            WiFi.RSSI(), WiFi.localIP().toString().c_str());
    };
    int i = *netIndex;
    if (i >= 0 && i < n && *channel > 0) {
        g_lastReason = 0;
        WiFi.begin(nets[i].ssid.c_str(), nets[i].pass.c_str(), *channel, bssid, true);
        uint32_t until = millis() + std::min<uint32_t>(6000, remaining());
        while ((int32_t)(millis() - until) < 0 && WiFi.status() != WL_CONNECTED) delay(20);
        if (WiFi.status() == WL_CONNECTED) {
            remember(i);
            return true;
        }
        LOG("wifi", "cached access point did not answer (%s); trying the saved networks", reasonName(g_lastReason));
        WiFi.disconnect();
    }
    for (int k = 0; k < n && remaining() > 1000; k++) {
        Outcome o = tryConnect(nets[k].ssid, nets[k].pass, std::min<uint32_t>(8000, remaining()), nullptr);
        if (o == Outcome::Connected) {
            remember(k);
            if (k > 0) rememberSuccess(nets[k].ssid, nets[k].pass);
            *netIndex = 0;  // rememberSuccess moved it to the front
            return true;
        }
    }
    LOG("wifi", "no network within %lu ms", capMs);
    *channel = 0;  // forget the cache: the access point may have moved
    return false;
}

bool connectSaved(AbortFn abort) {
    wifiInit();
    Network nets[MAX_NETWORKS];
    int n = loadNetworks(nets);
    if (n == 0) {
        LOG("wifi", "no saved networks");
        return false;
    }
    WiFi.setAutoReconnect(false);
    if (WiFi.getMode() != WIFI_STA) WiFi.mode(WIFI_STA);
    applyCountry();
    for (int i = 0; i < n; i++) {
        LOG("wifi", "trying saved network %d/%d: %s", i + 1, n, nets[i].ssid.c_str());
        uint32_t t0 = millis();
        Outcome o = tryConnect(nets[i].ssid, nets[i].pass, CONNECT_TIMEOUT_MS, abort);
        LOG("wifi", "  %s after %lu ms", outcomeName(o), millis() - t0);
        if (o == Outcome::Connected) {
            LOG("wifi", "online: %s, IP %s, RSSI %d dBm, channel %d", nets[i].ssid.c_str(),
                WiFi.localIP().toString().c_str(), WiFi.RSSI(), WiFi.channel());
            rememberSuccess(nets[i].ssid, nets[i].pass);
            return true;
        }
        if (o == Outcome::Aborted) return false;
    }
    return false;
}

// ---------------------------------------------------------------- portal

struct ScanNet {
    String ssid;
    int32_t rssi;
    bool secure;
    int32_t channel;
};

static std::vector<ScanNet> g_scan;
static int g_apChannel = 1;
static bool g_scanning = false;

static void collectScan(int n) {
    g_scan.clear();
    for (int i = 0; i < n; i++) {
        String s = WiFi.SSID(i);
        if (s.isEmpty()) continue;  // hidden network: the user types its name
        int32_t rssi = WiFi.RSSI(i);
        auto it = std::find_if(g_scan.begin(), g_scan.end(), [&](const ScanNet& x) { return x.ssid == s; });
        if (it != g_scan.end()) {
            if (rssi > it->rssi) { it->rssi = rssi; it->channel = WiFi.channel(i); }
            continue;
        }
        g_scan.push_back({s, rssi, WiFi.encryptionType(i) != WIFI_AUTH_OPEN, WiFi.channel(i)});
    }
    std::sort(g_scan.begin(), g_scan.end(), [](const ScanNet& a, const ScanNet& b) { return a.rssi > b.rssi; });
    WiFi.scanDelete();
    LOG("scan", "%u networks (2.4 GHz only; the ESP32-S3 has no 5 GHz radio)", (unsigned)g_scan.size());
    for (auto& x : g_scan) LOG("scan", "  %4d dBm  ch %2d  %s%s", (int)x.rssi, (int)x.channel, x.ssid.c_str(), x.secure ? "" : "  (open)");
}

static String jsonEscape(const String& s) {
    String o;
    o.reserve(s.length() + 4);
    for (size_t i = 0; i < s.length(); i++) {
        char c = s[i];
        if (c == '"' || c == '\\') { o += '\\'; o += c; }
        else if ((uint8_t)c < 0x20) { char b[8]; snprintf(b, sizeof b, "\\u%04x", c); o += b; }
        else o += c;
    }
    return o;
}

enum class Attempt { Idle, Connecting, Ok, Fail };

struct PortalState {
    Attempt attempt = Attempt::Idle;
    String ssid, pass, message, name, email;
    bool startRequested = false;
    uint32_t okAt = 0;
};

PortalResult runPortal(const PortalHooks& hooks, String& connectedSsid) {
    wifiInit();
    const ApInfo& ap = apInfo();
    LOG("setup", "entering setup mode");

    // 1. Scan first (STA only, no AP yet), so the page has a list at once and the AP can
    //    sit on the channel of the strongest network: joining it then won't move the AP's
    //    channel and kick the phone off.
    if (WiFi.getMode() != WIFI_MODE_NULL) WiFi.disconnect();
    WiFi.mode(WIFI_STA);
    applyCountry();
    LOG("scan", "scanning");
    collectScan(WiFi.scanNetworks(false, false));
    // Channels 12 and 13 are legal here, but many phones never show an AP on them, so the
    // setup AP stays on 1-11: the strongest network's channel if it is in that range.
    int channel = 1;
    for (auto& x : g_scan)
        if (x.channel >= 1 && x.channel <= 11) { channel = x.channel; break; }
    g_apChannel = channel;

    // 2. The one e-ink screen for setup (skipped by the caller if it is already showing).
    if (hooks.drawSetupScreen) hooks.drawSetupScreen();

    // 3. Access point, DNS and web server.
    WiFi.mode(WIFI_AP_STA);
    WiFi.setAutoReconnect(false);
    WiFi.softAPConfig(AP_IP, AP_IP, IPAddress(255, 255, 255, 0));
    if (!WiFi.softAP(ap.ssid.c_str(), ap.pass.c_str(), channel, 0, 4)) {
        LOG("ap", "softAP failed on channel %d, using channel 1", channel);
        channel = g_apChannel = 1;
        if (!WiFi.softAP(ap.ssid.c_str(), ap.pass.c_str(), channel, 0, 4)) LOG("ap", "softAP failed to start");
    }
    LOG("ap", "up: %s, password %s, channel %d, IP %s", ap.ssid.c_str(), ap.pass.c_str(), channel,
        WiFi.softAPIP().toString().c_str());
    LOG("ap", "QR payload: %s", ap.qrPayload.c_str());

    DNSServer dns;
    dns.setErrorReplyCode(DNSReplyCode::NoError);
    dns.start(53, "*", AP_IP);
    LOG("dns", "answering every name with %s", AP_IP.toString().c_str());

    WebServer server(80);
    PortalState st;
    const String home = "http://" + AP_IP.toString() + "/";

    auto redirect = [&](const char* why) {
        LOG("http", "%s %s%s -> portal (%s)", server.method() == HTTP_GET ? "GET" : "POST",
            server.hostHeader().c_str(), server.uri().c_str(), why);
        server.sendHeader("Location", home, true);
        server.sendHeader("Cache-Control", "no-store");
        server.send(302, "text/plain", "");
    };
    auto onPortalHost = [&]() { return server.hostHeader() == AP_IP.toString(); };

    server.on("/", HTTP_GET, [&]() {
        if (!onPortalHost()) return redirect("foreign host");
        LOG("http", "GET / (setup page)");
        server.sendHeader("Cache-Control", "no-store");
        server.send_P(200, "text/html", PORTAL_PAGE);
    });
    // Captive-portal probes. Any answer other than the expected one makes the phone open
    // the portal; a redirect to the page is what all of them handle best.
    for (const char* probe : {"/hotspot-detect.html", "/library/test/success.html",  // Apple
                              "/generate_204", "/gen_204",                            // Android, Chrome
                              "/connecttest.txt", "/ncsi.txt", "/redirect",          // Windows
                              "/canonical.html", "/success.txt"}) {                  // Firefox, others
        server.on(probe, [&, probe]() { redirect("probe"); });
    }
    server.on("/scan", HTTP_GET, [&]() {
        if (server.hasArg("refresh") && !g_scanning && st.attempt != Attempt::Connecting) {
            LOG("scan", "rescan requested");
            WiFi.scanNetworks(true, false);
            g_scanning = true;
        }
        String j = "{\"ask_name\":";
        j += hooks.askName ? "true" : "false";
        j += ",\"name\":\"" + jsonEscape(hooks.suggestedName) + "\",\"email\":\"" + jsonEscape(hooks.suggestedEmail) + "\",\"scanning\":";
        j += g_scanning ? "true" : "false";
        j += ",\"networks\":[";
        for (size_t i = 0; i < g_scan.size(); i++) {
            if (i) j += ',';
            j += "{\"ssid\":\"" + jsonEscape(g_scan[i].ssid) + "\",\"rssi\":" + String(g_scan[i].rssi) +
                 ",\"secure\":" + (g_scan[i].secure ? "true" : "false") + "}";
        }
        j += "]}";
        server.sendHeader("Cache-Control", "no-store");
        server.send(200, "application/json", j);
    });
    server.on("/connect", HTTP_POST, [&]() {
        String ssid = server.arg("ssid"), pass = server.arg("pass"), name = server.arg("name"), email = server.arg("email");
        ssid.trim();
        name.trim();
        email.trim();
        if (name.length() > 40) name = name.substring(0, 40);
        String err;
        if (ssid.isEmpty() || ssid.length() > 32) err = "Enter a network name.";
        else if (pass.length() > 0 && (pass.length() < 8 || pass.length() > 63)) err = "Wi-Fi passwords are 8 to 63 characters.";
        else if (st.attempt == Attempt::Connecting) err = "Already connecting, wait a moment.";
        else if (hooks.askName && email.isEmpty()) err = "Enter your email address: the frame sends its reminders there.";
        else if (email.length() && (email.length() > 100 || email.indexOf('@') < 1 || email.indexOf('.', email.indexOf('@')) < 0 || email.indexOf(' ') >= 0))
            err = "That email address does not look right.";
        if (err.length()) {
            LOG("http", "POST /connect rejected: %s", err.c_str());
            server.send(200, "application/json", "{\"ok\":false,\"message\":\"" + jsonEscape(err) + "\"}");
            return;
        }
        LOG("http", "POST /connect ssid=\"%s\" (password %u chars)", ssid.c_str(), pass.length());
        st.ssid = ssid;
        st.pass = pass;
        st.name = name;
        st.email = email;
        st.startRequested = true;  // run outside the handler so the reply goes out first
        st.attempt = Attempt::Connecting;
        st.message = "";
        // joining a network on another channel moves the AP there too, and the phone may drop
        int target = 0;
        for (auto& x : g_scan)
            if (x.ssid == ssid) { target = x.channel; break; }
        bool moving = target && target != g_apChannel;
        if (moving) LOG("setup", "%s is on channel %d, the AP on %d: the phone may drop off", ssid.c_str(), target, g_apChannel);
        server.send(200, "application/json", String("{\"ok\":true,\"moving\":") + (moving ? "true" : "false") + "}");
    });
    server.on("/status", HTTP_GET, [&]() {
        const char* s = st.attempt == Attempt::Connecting ? "connecting"
                      : st.attempt == Attempt::Ok         ? "ok"
                      : st.attempt == Attempt::Fail       ? "fail" : "idle";
        server.sendHeader("Cache-Control", "no-store");
        server.send(200, "application/json", String("{\"state\":\"") + s + "\",\"ssid\":\"" + jsonEscape(st.ssid) +
                                                 "\",\"message\":\"" + jsonEscape(st.message) + "\"}");
    });
    server.onNotFound([&]() { redirect("not found"); });
    server.begin();
    LOG("http", "web server on port 80");

    uint32_t lastClient = millis();
    uint32_t lastLog = 0;
    PortalResult result = PortalResult::TimedOut;

    for (;;) {
        dns.processNextRequest();
        server.handleClient();
        if (hooks.tick) hooks.tick();

        if (g_scanning) {
            int n = WiFi.scanComplete();
            if (n >= 0 || n == WIFI_SCAN_FAILED) {
                collectScan(n > 0 ? n : 0);
                g_scanning = false;
            }
        }

        if (st.startRequested) {
            st.startRequested = false;
            delay(100);  // let the /connect reply leave
            LOG("setup", "trying %s with the AP still up", st.ssid.c_str());
            uint32_t t0 = millis();
            // keep serving DNS/HTTP while we wait, so the phone page can poll /status
            Outcome o = tryConnect(st.ssid, st.pass, CONNECT_TIMEOUT_MS, [&]() {
                dns.processNextRequest();
                server.handleClient();
                return false;
            });
            LOG("setup", "  %s after %lu ms", outcomeName(o), millis() - t0);
            if (o == Outcome::Connected) {
                st.attempt = Attempt::Ok;
                st.okAt = millis();
                LOG("setup", "online: IP %s, channel %d; saving and keeping the AP up %lus for the phone",
                    WiFi.localIP().toString().c_str(), WiFi.channel(), PORTAL_LINGER_MS / 1000);
                rememberSuccess(st.ssid, st.pass);
                if (hooks.frameName && st.name.length()) *hooks.frameName = st.name;
                if (hooks.ownerEmail) *hooks.ownerEmail = st.email;
            } else {
                uint8_t primary = 0;
                wifi_second_chan_t second;
                esp_wifi_get_channel(&primary, &second);
                if (primary != g_apChannel) {
                    LOG("ap", "radio left on channel %u after the failed attempt: restarting the AP on %d", primary, g_apChannel);
                    WiFi.softAP(ap.ssid.c_str(), ap.pass.c_str(), g_apChannel, 0, 4);
                }
                st.attempt = Attempt::Fail;
                st.message = o == Outcome::AuthFailed ? "Wrong password. Check it and try again."
                           : o == Outcome::NotFound   ? "The frame can't see that network. Is it 2.4 GHz and in range?"
                                                      : "Couldn't connect. Try again, or move the frame closer to the router.";
            }
        }

        if (st.attempt == Attempt::Ok && millis() - st.okAt > PORTAL_LINGER_MS) {
            connectedSsid = st.ssid;
            result = PortalResult::Connected;
            break;
        }

        if (WiFi.softAPgetStationNum() > 0) lastClient = millis();
        if (st.attempt != Attempt::Connecting && st.attempt != Attempt::Ok && millis() - lastClient > PORTAL_IDLE_MS) {
            LOG("setup", "no phone for %lu min, leaving setup mode", PORTAL_IDLE_MS / 60000);
            result = PortalResult::TimedOut;
            break;
        }
        if (millis() - lastLog > 60000) {
            lastLog = millis();
            LOG("setup", "waiting: %u phone(s) on the AP, idle %lus", WiFi.softAPgetStationNum(),
                (millis() - lastClient) / 1000);
        }
        delay(2);
    }

    server.stop();
    dns.stop();
    WiFi.softAPdisconnect(true);
    WiFi.mode(WIFI_STA);  // keeps the STA connection, if any
    LOG("ap", "stopped");
    if (result == PortalResult::Connected)
        LOG("setup", "done, online as %s, IP %s", connectedSsid.c_str(), WiFi.localIP().toString().c_str());
    return result;
}

// ---------------------------------------------------------------- normal operation

static uint32_t g_offlineSince = 0;  // 0 = online
static uint32_t g_nextRetry = 0;
static uint32_t g_backoff = 5000;
static const uint32_t BACKOFF_MAX = 5UL * 60 * 1000;

void linkBegin() {
    wifiInit();
    WiFi.setAutoReconnect(false);  // reconnects are ours, with backoff
    if (WiFi.status() == WL_CONNECTED) {
        g_offlineSince = 0;
    } else {
        g_offlineSince = millis() | 1;
        g_nextRetry = millis() + g_backoff;
        LOG("link", "starting offline, first retry in %lus", g_backoff / 1000);
    }
}

void linkLoop(AbortFn abort) {
    bool up = WiFi.status() == WL_CONNECTED;
    if (up) {
        if (g_offlineSince) {
            LOG("link", "back online after %lus", (millis() - g_offlineSince) / 1000);
            g_offlineSince = 0;
            g_backoff = 5000;
        }
        return;
    }
    if (!g_offlineSince) {
        g_offlineSince = millis() | 1;
        g_backoff = 5000;
        g_nextRetry = millis() + g_backoff;
        LOG("link", "connection lost, retry in %lus (setup mode is not entered)", g_backoff / 1000);
        return;
    }
    if ((int32_t)(millis() - g_nextRetry) < 0) return;
    LOG("link", "offline %lus, retrying saved networks", (millis() - g_offlineSince) / 1000);
    if (connectSaved(abort)) {
        LOG("link", "back online after %lus", (millis() - g_offlineSince) / 1000);
        g_offlineSince = 0;
        g_backoff = 5000;
        return;
    }
    g_backoff = std::min(g_backoff * 2, BACKOFF_MAX);
    g_nextRetry = millis() + g_backoff;
    LOG("link", "still offline, next retry in %lus", g_backoff / 1000);
}

bool online() { return WiFi.status() == WL_CONNECTED; }

uint32_t offlineMs() { return g_offlineSince ? millis() - g_offlineSince : 0; }

}  // namespace wifisetup
