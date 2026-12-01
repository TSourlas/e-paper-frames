#include "server_link.h"

#include <ArduinoJson.h>
#include <HTTPClient.h>
#include <LittleFS.h>
#include <NetworkClientSecure.h>
#include <Preferences.h>
#include <Update.h>
#include <WiFi.h>
#include <esp_mac.h>
#include <esp_ota_ops.h>
#include <esp_random.h>
#include <mbedtls/sha256.h>

#include "battery.h"
#include "ca_roots.h"
#include "netlog.h"
#include "power.h"
#include "screens.h"

#define LOG(fmt, ...) netlog::printf("[server] " fmt "\n", ##__VA_ARGS__)

#ifndef FW_VERSION
#define FW_VERSION "dev"
#endif
#ifndef SERVER_URL
#error "set server_url in firmware/secrets.ini (the frames server's https address, the same for every frame)"
#endif

// Arduino marks a new firmware good as soon as it starts; we want to decide ourselves.
extern "C" bool verifyRollbackLater() { return true; }

namespace serverlink {

static const size_t FRAME_BYTES = 800 * 480 / 2;
static const uint32_t POLL_MS = 30000;
static const uint32_t MIN_REDRAW_MS = 180000;  // at most one automatic redraw every 3 minutes
static const uint32_t MAX_BACKOFF_MS = 15UL * 60 * 1000;
static const uint32_t REPORT_EVERY_MS = 15UL * 60 * 1000;
static const uint32_t BOOT_CONFIRM_MS = 5UL * 60 * 1000;
static const char* CURRENT = "/current.bin";  // the picture on the panel, kept for the offline mark

static const uint32_t ENROLL_MS = 60000;  // while waiting to be accepted

static String g_id, g_token, g_url, g_shown, g_etag, g_lastError, g_badFw, g_state, g_name;
static uint32_t g_nextPoll = 0, g_backoff = POLL_MS, g_lastDraw = 0, g_lastContact = 0, g_lastReport = 0;
static uint32_t g_nextEnroll = 0;
static bool g_everDrawn = false, g_force = false, g_redrawNeeded = false, g_pendingVerify = false;
static uint8_t* g_buf = nullptr;  // download buffer in PSRAM
static String g_email;            // owner email (setup page or admin)
static bool g_portalDirty = false;  // setup page values not yet sent
static time_t g_nextCheckAt = 0;
static int g_marks = 0, g_drawnMarks = 0;  // screens::MARK_* wanted / on the panel

// ---------------------------------------------------------------- settings

// The frame's own secret: 32 random bytes, base64url. Made once, on the frame.
static String newToken() {
    static const char* abc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
    uint8_t b[33];
    esp_fill_random(b, sizeof b);
    String t;
    for (int i = 0; i < 33; i += 3) {
        uint32_t v = (b[i] << 16) | (b[i + 1] << 8) | b[i + 2];
        for (int k = 3; k >= 0; k--) t += abc[(v >> (6 * k)) & 63];
    }
    return t;  // 44 characters
}

static String hwId() {
    uint8_t m[6];
    esp_read_mac(m, ESP_MAC_WIFI_STA);
    char s[13];
    snprintf(s, sizeof s, "%02x%02x%02x%02x%02x%02x", m[0], m[1], m[2], m[3], m[4], m[5]);
    return s;
}

static void put(const char* key, const String& v) {
    Preferences p;
    p.begin("srv", false);
    p.putString(key, v);
    p.end();
}

static void load() {
    Preferences p;
    p.begin("srv", false);
    g_id = p.getString("id", "");
    g_token = p.getString("token", "");
    g_url = p.getString("url", SERVER_URL);
    g_shown = p.getString("shown", "");
    g_badFw = p.getString("badfw", "");
    g_state = p.getString("state", "");
    g_name = p.getString("name", "");
    g_email = p.getString("email", "");
    g_portalDirty = p.getString("pdirty", "") == "1";
    // frames provisioned by hand before enrolment existed are accepted already
    if (g_state.isEmpty() && g_id.length() && g_token.length()) g_state = "active";
    p.end();
}

bool provisioned() { return g_state == "active" && g_id.length() && g_token.length() && g_url.startsWith("https://"); }

String state() { return g_state.length() ? g_state : String("unregistered"); }

// Kept as a fallback: sets id and token by hand (they must exist on the server).
void provision(const String& id, const String& token, const String& url) {
    String u = url;
    while (u.endsWith("/")) u.remove(u.length() - 1);
    put("id", id);
    put("token", token);
    put("url", u);
    put("state", "active");
    load();
    g_nextPoll = millis();
    LOG("provisioned as %s for %s (token %u chars)", g_id.c_str(), g_url.c_str(), g_token.length());
}

// Forget the server identity: the frame makes a new token and asks to join again.
void unprovision() {
    Preferences p;
    p.begin("srv", false);
    for (const char* k : {"id", "token", "url", "state", "shown"}) p.remove(k);
    p.end();
    LittleFS.remove("/current.bin");
    load();
    g_token = newToken();
    put("token", g_token);
    g_nextEnroll = millis();
    LOG("server identity forgotten; new token made, will ask to join again");
}

void setName(const String& name) {
    String n = name;
    n.trim();
    if (n.length() > 40) n = n.substring(0, 40);
    g_name = n;
    put("name", n);
    if (!provisioned()) g_nextEnroll = millis();  // ask with the new name
}

static void saveShown(const String& hash) {
    Preferences p;
    p.begin("srv", false);
    p.putString("shown", hash);
    p.end();
}

// ---------------------------------------------------------------- boot

void begin() {
    load();
    if (g_token.isEmpty()) {
        g_token = newToken();
        put("token", g_token);
        LOG("made this frame's token (device %s)", hwId().c_str());
    }
    // An update is recorded as "trying" before it is installed. Booting anything else after
    // that means the new firmware was rolled back: never accept that version again.
    {
        Preferences p;
        p.begin("srv", false);
        String trying = p.getString("trying", "");
        if (trying.length() && trying != FW_VERSION) {
            p.putString("badfw", trying);
            g_badFw = trying;
            g_lastError = "firmware " + trying + " failed and was rolled back";
            LOG("%s; it will be refused from now on", g_lastError.c_str());
        }
        if (trying.length()) p.remove("trying");
        p.end();
    }
    const esp_partition_t* run = esp_ota_get_running_partition();
    esp_ota_img_states_t st;
    if (esp_ota_get_state_partition(run, &st) == ESP_OK && st == ESP_OTA_IMG_PENDING_VERIFY) {
        g_pendingVerify = true;
        LOG("firmware %s on %s is new: it must reach %s within %lu min or the previous one comes back",
            FW_VERSION, run->label, "the server", BOOT_CONFIRM_MS / 60000);
    }
    LOG("firmware %s, partition %s, %s", FW_VERSION, run->label,
        provisioned() ? ("frame " + g_id + ", showing " + (g_shown.length() ? g_shown : String("nothing yet"))).c_str()
                      : ("not accepted yet (" + state() + "), device " + hwId()).c_str());
    g_everDrawn = LittleFS.exists(CURRENT);
    g_buf = (uint8_t*)ps_malloc(FRAME_BYTES);
}

// Always on: the panel still shows this picture (e-ink keeps it without power): load it into
// memory so marks can be drawn on top later, without redrawing now.
void loadCurrent() {
    if (provisioned() && LittleFS.exists(CURRENT)) screens::loadPicture(CURRENT);
}

void bootCheck(bool online) {
    if (!g_pendingVerify) return;
    (void)online;
    bool ok = g_lastContact != 0;  // the server answered a poll or an enrolment
    if (ok) {
        esp_ota_mark_app_valid_cancel_rollback();
        g_pendingVerify = false;
        LOG("firmware %s confirmed good", FW_VERSION);
    } else if (millis() > BOOT_CONFIRM_MS) {
        LOG("firmware %s never got through: rolling back", FW_VERSION);
        delay(200);
        esp_ota_mark_app_invalid_rollback_and_reboot();
    }
}

// ---------------------------------------------------------------- HTTP

static bool clockSet() { return time(nullptr) > 1735689600; }  // after 2025-01-01: TLS can check dates

static void ensureClock() {
    static bool started = false;
    if (!started) {
        configTzTime("EET-2EEST,M3.5.0/3,M10.5.0/4", "pool.ntp.org", "time.cloudflare.com");
        started = true;
    }
    for (int i = 0; i < 50 && !clockSet(); i++) delay(100);
}

static void beginRequest(HTTPClient& http, NetworkClientSecure& tls, const String& url) {
    tls.setCACert(CA_ROOTS);
    tls.setTimeout(15);
    http.setConnectTimeout(10000);
    http.setTimeout(15000);
    http.begin(tls, url);
    http.addHeader("Authorization", "Bearer " + g_token);
    http.setUserAgent("eink-frame/" FW_VERSION);
}

static bool sha256Matches(const uint8_t* data, size_t len, const String& hex) {
    uint8_t sum[32];
    mbedtls_sha256(data, len, sum, 0);
    char out[65];
    for (int i = 0; i < 32; i++) sprintf(out + i * 2, "%02x", sum[i]);
    return hex.equalsIgnoreCase(out);
}

// One TLS connection per wake (or per poll when always on): check-in, image and the "shown"
// report reuse it, so a wake costs a single handshake.
static NetworkClientSecure* g_tls = nullptr;
static HTTPClient g_http;

static void sessionBegin(const String& url) {
    if (!g_tls) {
        g_tls = new NetworkClientSecure();
        g_tls->setCACert(CA_ROOTS);
        g_tls->setTimeout(15);
    }
    g_http.setReuse(true);
    g_http.setConnectTimeout(10000);
    g_http.setTimeout(15000);
    g_http.begin(*g_tls, url);
    g_http.addHeader("Authorization", "Bearer " + g_token);
    g_http.setUserAgent("eink-frame/" FW_VERSION);
}

void sessionClose() {
    g_http.end();
    if (g_tls) g_tls->stop();
}

static bool download(const String& url, const String& sha) {
    sessionBegin(url);
    int code = g_http.GET();
    if (code != 200) {
        g_lastError = "image HTTP " + String(code);
        g_http.end();
        return false;
    }
    int len = g_http.getSize();
    if (len != (int)FRAME_BYTES) {
        g_lastError = "image size " + String(len);
        g_http.end();
        return false;
    }
    WiFiClient* s = g_http.getStreamPtr();
    size_t got = 0;
    uint32_t t0 = millis();
    while (got < FRAME_BYTES && millis() - t0 < 30000) {
        size_t n = s->readBytes(g_buf + got, FRAME_BYTES - got);
        if (n == 0 && !s->connected()) break;
        got += n;
    }
    g_http.end();  // keeps the connection for the next request
    if (got != FRAME_BYTES) {
        g_lastError = "image cut off at " + String(got);
        return false;
    }
    if (!sha256Matches(g_buf, FRAME_BYTES, sha)) {
        g_lastError = "image sha256 mismatch";
        return false;
    }
    LOG("downloaded and verified %u bytes in %lu ms", (unsigned)got, millis() - t0);
    return true;
}

// what the frame reports with every check-in; filled in by main
static Power g_power;
void setPower(const Power& p) { g_power = p; }

static void addTelemetry(JsonDocument& d) {
    d["shown_hash"] = g_shown;
    d["rssi"] = WiFi.RSSI();
    d["ssid"] = WiFi.SSID();
    d["channel"] = WiFi.channel();
    d["fw"] = FW_VERSION;
    d["uptime_s"] = millis() / 1000;
    d["free_heap"] = ESP.getFreeHeap();
    d["free_psram"] = ESP.getFreePsram();
    d["last_error"] = g_lastError;
    if (g_power.mv > 0) {
        d["battery_mv"] = g_power.mv;
        d["battery_pct"] = g_power.pct;
    }
    d["charging"] = g_power.charging;
    d["power"] = g_power.usb ? "usb" : "battery";
    d["wake"] = g_power.wake;
    d["awake_ms"] = g_power.awakeMs;
    d["boot_count"] = g_power.boots;
    d["display"] = screens::panelState();
}

// "now showing": sent on the same connection, before Wi-Fi goes off for the refresh
static void reportShown(const String& hash) {
    sessionBegin(g_url + "/v1/frame/" + g_id + "/report");
    g_http.addHeader("Content-Type", "application/json");
    JsonDocument d;
    addTelemetry(d);
    d["shown_hash"] = hash;
    String body;
    serializeJson(d, body);
    int code = g_http.POST(body);
    g_http.end();
    g_lastReport = millis();
    LOG("report: HTTP %d (showing %s)", code, hash.c_str());
}

// ---------------------------------------------------------------- OTA

static void updateFirmware(const String& version, const String& url, const String& sha, size_t size) {
    LOG("firmware %s offered (running %s): downloading %u bytes", version.c_str(), FW_VERSION, (unsigned)size);
    NetworkClientSecure tls;
    HTTPClient http;
    beginRequest(http, tls, url);
    int code = http.GET();
    if (code != 200 || http.getSize() != (int)size) {
        g_lastError = "fw HTTP " + String(code) + " size " + String(http.getSize());
        LOG("%s", g_lastError.c_str());
        http.end();
        return;
    }
    if (!Update.begin(size, U_FLASH)) {
        g_lastError = String("fw begin: ") + Update.errorString();
        http.end();
        return;
    }
    mbedtls_sha256_context ctx;
    mbedtls_sha256_init(&ctx);
    mbedtls_sha256_starts(&ctx, 0);
    WiFiClient* s = http.getStreamPtr();
    uint8_t chunk[2048];
    size_t done = 0;
    uint32_t t0 = millis(), lastLog = 0;
    while (done < size && millis() - t0 < 180000) {
        size_t n = s->readBytes(chunk, std::min(sizeof chunk, size - done));
        if (n == 0) {
            if (!s->connected()) break;
            continue;
        }
        mbedtls_sha256_update(&ctx, chunk, n);
        if (Update.write(chunk, n) != n) break;
        done += n;
        if (millis() - lastLog > 5000) {
            lastLog = millis();
            LOG("  %u%%", (unsigned)(done * 100 / size));
        }
    }
    http.end();
    uint8_t sum[32];
    mbedtls_sha256_finish(&ctx, sum);
    mbedtls_sha256_free(&ctx);
    char hex[65];
    for (int i = 0; i < 32; i++) sprintf(hex + i * 2, "%02x", sum[i]);
    if (done != size || !sha.equalsIgnoreCase(hex)) {
        Update.abort();
        g_lastError = done != size ? "fw cut off" : "fw sha256 mismatch";
        LOG("update refused: %s", g_lastError.c_str());
        return;
    }
    {
        Preferences p;
        p.begin("srv", false);
        p.putString("trying", version);
        p.end();
    }
    if (!Update.end(true)) {
        g_lastError = String("fw end: ") + Update.errorString();
        LOG("%s", g_lastError.c_str());
        return;
    }
    LOG("firmware %s verified and installed; restarting into it", version.c_str());
    power::rememberUsbForRestart(power::rtc().lastUsb);  // the restart wipes the sleep state (0.6.6)
    delay(300);
    ESP.restart();
}

// ---------------------------------------------------------------- joining

// Asks the server to accept this frame (or whether it has been). Idempotent.
String enrollNow() {
    if (WiFi.status() != WL_CONNECTED) return state();
    ensureClock();
    if (!clockSet()) return state();
    NetworkClientSecure tls;
    HTTPClient http;
    tls.setCACert(CA_ROOTS);
    tls.setTimeout(15);
    http.setConnectTimeout(10000);
    http.setTimeout(15000);
    http.begin(tls, g_url + "/v1/enroll");
    http.addHeader("Content-Type", "application/json");
    http.setUserAgent("eink-frame/" FW_VERSION);
    JsonDocument d;
    d["hw_id"] = hwId();
    d["name"] = g_name;
    d["token"] = g_token;
    String body;
    serializeJson(d, body);
    int code = http.POST(body);
    String resp = http.getString();
    http.end();
    JsonDocument r;
    if ((code == 200 || code == 202 || code == 403) && !deserializeJson(r, resp)) {
        g_lastContact = millis();
        String id = r["id"] | "", st = r["status"] | "";
        bool changed = st != g_state || id != g_id;
        if (id.length()) {
            g_id = id;
            put("id", id);
        }
        g_state = st;
        put("state", st);
        if (changed) LOG("enrolment: %s as %s", st.c_str(), g_id.c_str());
        if (st == "active") {
            g_redrawNeeded = true;  // first picture from the server, whatever the panel shows now
            g_nextPoll = millis();
            g_backoff = POLL_MS;
        }
        g_nextEnroll = millis() + (st == "rejected" ? 30UL * 60 * 1000 : ENROLL_MS);
    } else {
        g_lastError = "enrol HTTP " + String(code);
        g_nextEnroll = millis() + ENROLL_MS * 2;
        LOG("enrolment failed: HTTP %d; trying again in %lus", code, ENROLL_MS * 2 / 1000);
    }
    return state();
}

String deviceName() {
    String hw = hwId().substring(8);
    hw.toUpperCase();
    return g_name.length() ? g_name : "Frame " + hw;
}

// ---------------------------------------------------------------- check-in

struct Plan {
    bool ok = false;
    String hash, url, sha;
};

static void fail(const String& why) {
    g_lastError = why;
    g_backoff = std::min(g_backoff * 2, MAX_BACKOFF_MS);
    g_nextPoll = millis() + g_backoff;
    LOG("check-in failed: %s; next try in %lus", why.c_str(), g_backoff / 1000);
}

static bool otaAllowed() { return g_power.usb || g_power.charging || g_power.pct > 30; }

// POST /v1/frame/{id}/checkin with all telemetry; applies clock, wake time, name/email and a
// firmware offer; returns what to show.
static Plan checkin() {
    Plan plan;
    ensureClock();
    if (!clockSet()) {
        fail("no time from NTP yet");
        return plan;
    }
    sessionBegin(g_url + "/v1/frame/" + g_id + "/checkin");
    g_http.addHeader("Content-Type", "application/json");
    JsonDocument d;
    addTelemetry(d);
    if (g_portalDirty) {
        d["portal"]["name"] = g_name;
        d["portal"]["email"] = g_email;
    }
    String body;
    serializeJson(d, body);
    int code = g_http.POST(body);
    if (code <= 0) {
        sessionClose();
        fail("check-in: " + HTTPClient::errorToString(code));
        return plan;
    }
    if (code != 200) {
        g_http.end();
        if (code == 401) {
            // removed in the admin, or replaced: go back to asking to join
            LOG("server no longer knows this frame (401): asking to join again");
            g_state = "";
            put("state", "");
            g_nextEnroll = millis();
            return plan;
        }
        fail("check-in HTTP " + String(code));
        return plan;
    }
    String resp = g_http.getString();
    g_http.end();
    JsonDocument r;
    if (deserializeJson(r, resp)) {
        fail("check-in: bad JSON");
        return plan;
    }
    g_lastContact = millis();
    if (g_backoff != POLL_MS) LOG("server answering again");
    g_backoff = POLL_MS;
    g_nextPoll = millis() + std::max(10, r["poll_s"] | 30) * 1000UL;

    // the server's clock: the sleep timer drifts, and the next wake is in its time
    time_t st = r["server_time"] | 0;
    if (st > 1735689600 && labs((long)(st - time(nullptr))) > 2) {
        struct timeval tv = {st, 0};
        settimeofday(&tv, nullptr);
        LOG("clock set from the server (was off by %lds)", (long)(st - time(nullptr)));
    }
    g_nextCheckAt = r["next_check_at"] | 0;

    // name and email: the server's are the truth once it has ours
    String name = r["name"] | "", email = r["email"] | "";
    if (g_portalDirty) {
        g_portalDirty = false;
        put("pdirty", "");
        LOG("setup page values sent to the server");
    }
    if (name.length() && name != g_name) {
        g_name = name;
        put("name", name);
    }
    if (email != g_email) {
        g_email = email;
        put("email", email);
    }

    JsonObject fw = r["fw"];
    if (!fw.isNull()) {
        String v = fw["version"] | "";
        if (v == g_badFw) {
            static uint32_t told = 0;
            if (!told || millis() - told > 3600000) {
                told = millis() | 1;
                LOG("firmware %s offered again, but it failed here before: refusing", v.c_str());
            }
        } else if (v.length() && v != FW_VERSION) {
            if (otaAllowed()) {
                sessionClose();
                updateFirmware(v, fw["url"].as<String>(), fw["sha256"].as<String>(), fw["size"].as<size_t>());
            } else {
                LOG("firmware %s waits: battery %d%%, updates need over 30%% or USB", v.c_str(), g_power.pct);
            }
        }
    }
    plan.ok = true;
    plan.hash = r["hash"] | "";
    plan.url = r["image_url"] | "";
    plan.sha = r["sha256"] | "";
    return plan;
}

static void saveCurrent(const String& hash) {
    g_shown = hash;
    g_everDrawn = true;
    g_force = g_redrawNeeded = false;
    g_lastError = "";
    saveShown(hash);
    File f = LittleFS.open(CURRENT, "w");
    if (f) {
        f.write(g_buf, FRAME_BYTES);
        f.close();
    }
}

static bool tooSoon() {
    int64_t last = power::rtc().lastDrawEpoch;
    return !g_force && last > 0 && time(nullptr) - last < (int64_t)(MIN_REDRAW_MS / 1000);
}

// Always on: every 30 s.
static void poll() {
    Plan plan = checkin();
    if (!plan.ok) return;
    const bool redraw = g_force || g_redrawNeeded || g_marks != g_drawnMarks;
    if (plan.hash.isEmpty()) return;
    if (plan.hash == g_shown && !redraw) return;
    if (plan.hash == g_shown && LittleFS.exists(CURRENT)) {
        // same picture, different marks (offline, low battery): redraw from flash
        if (screens::drawPicture(CURRENT, g_marks)) g_drawnMarks = g_marks;
        g_force = g_redrawNeeded = false;
        return;
    }
    if (tooSoon()) {
        LOG("new picture %s waits (one redraw per 3 min)", plan.hash.c_str());
        return;
    }
    if (!g_buf) return fail("no PSRAM buffer");
    if (!download(plan.url, plan.sha)) return fail(g_lastError);
    if (!screens::drawFrame(g_buf, g_marks)) {
        g_lastError = strcmp(screens::panelState(), "not connected") == 0 ? "display not connected" : "draw failed";
        return fail(g_lastError);
    }
    power::rtc().lastDrawEpoch = time(nullptr);
    g_drawnMarks = g_marks;
    saveCurrent(plan.hash);
    reportShown(plan.hash);
}

void loop() {
    if (WiFi.status() != WL_CONNECTED) return;
    if (!provisioned()) {
        if ((int32_t)(millis() - g_nextEnroll) >= 0) enrollNow();
        return;
    }
    if ((int32_t)(millis() - g_nextPoll) >= 0 || g_force) poll();
}

// On battery: one check-in, maybe a picture, then the caller sleeps until nextCheckAt().
bool batteryCycle() {
    Plan plan = checkin();
    if (!plan.ok) return false;
    bootCheck(true);  // reached the server: a new firmware has proved itself
    const bool newPicture = plan.hash.length() && plan.hash != g_shown;
    const bool marksChanged = g_marks != (int)power::rtc().lowIcon * screens::MARK_LOW_BATTERY;
    bool downloaded = false;
    if (newPicture && (g_force || !tooSoon())) {
        if (g_buf && download(plan.url, plan.sha)) {
            downloaded = true;
            reportShown(plan.hash);  // before Wi-Fi goes off; a failed draw shows up at the next check-in
        }
    }
    sessionClose();
    WiFi.disconnect(true);
    WiFi.mode(WIFI_OFF);
    power::allowLightSleep(true);
    bool drew = false;
    if (downloaded) {
        drew = screens::drawFrame(g_buf, g_marks);
        if (drew) {
            power::rtc().lastDrawEpoch = time(nullptr);
            saveCurrent(plan.hash);
        } else {
            g_lastError = strcmp(screens::panelState(), "not connected") == 0 ? "display not connected" : "draw failed";
        }
    } else if ((marksChanged || g_force || g_redrawNeeded) && LittleFS.exists(CURRENT)) {
        drew = screens::drawPicture(CURRENT, g_marks);
        g_force = g_redrawNeeded = false;
    }
    power::allowLightSleep(false);
    if (drew) power::rtc().lowIcon = g_marks & screens::MARK_LOW_BATTERY;
    return true;
}

// Just tell the server how things are (battery empty): no picture, Wi-Fi off afterwards.
bool checkinOnly() {
    Plan plan = checkin();
    sessionClose();
    if (plan.ok) bootCheck(true);
    return plan.ok;
}

time_t nextCheckAt() { return g_nextCheckAt; }

void setMarks(int marks) { g_marks = marks; }

void setPortal(const String& name, const String& email) {
    if (name.length()) {
        g_name = name;
        put("name", name);
    }
    g_email = email;
    put("email", email);
    g_portalDirty = true;
    put("pdirty", "1");
}

String ownerEmail() { return g_email; }

// Before deep sleep: a firmware on probation that never reached the server goes back now
// (the bootloader would otherwise roll it back on the next wake without telling us why).
void bootCheckBeforeSleep() {
    if (!g_pendingVerify) return;
    if (g_lastContact) {
        esp_ota_mark_app_valid_cancel_rollback();
        g_pendingVerify = false;
    } else {
        LOG("firmware %s did not reach the server: rolling back", FW_VERSION);
        delay(100);
        esp_ota_mark_app_invalid_rollback_and_reboot();
    }
}

void reportNow() {
    if (!provisioned() || WiFi.status() != WL_CONNECTED) return;
    sessionBegin(g_url + "/v1/frame/" + g_id + "/report");
    g_http.addHeader("Content-Type", "application/json");
    JsonDocument d;
    addTelemetry(d);
    String body;
    serializeJson(d, body);
    int code = g_http.POST(body);
    g_http.end();
    g_lastReport = millis();
    LOG("report: HTTP %d (power state)", code);
}

void forceRefresh() {
    g_force = true;
    LOG("refresh requested");
}

void screenChanged() { g_redrawNeeded = true; }

uint32_t sinceContactMs() { return g_lastContact ? millis() - g_lastContact : millis(); }

String status() {
    if (!provisioned()) return "not accepted yet: " + state() + ", name \"" + deviceName() + "\", device " + hwId() + ", fw " FW_VERSION;
    return "frame " + g_id + " at " + g_url + ", showing " + (g_shown.length() ? g_shown : String("-")) + ", last contact " +
           (g_lastContact ? String((millis() - g_lastContact) / 1000) + "s ago" : String("never")) +
           (g_lastError.length() ? ", last error: " + g_lastError : String("")) + ", fw " FW_VERSION +
           (g_pendingVerify ? " (on probation)" : "") + (g_badFw.length() ? ", refuses " + g_badFw : String(""));
}

}  // namespace serverlink
