;// Seite nach einem Update neu laden (KAI-Bordgerät ab 0.1.163; 2026-12-04: der Knopf „Aufnahme“ kam auf der
// MS-BEISPIEL erst nach dem Neuladen des Browsers — „bitte einbauen“). Eine Aktualisierung startet nur den Gerätedienst
// neu, nicht den Browser am Monitor: der zeigte bis zum nächsten Einschalten die Seekarte/Pilot-Anzeige der alten
// Fassung, die neue Knöpfe nicht kennt.
// Eingebunden von seekarte.html und display.html. Der Gerätedienst setzt beim Ausliefern davor
// `var KAI_SEITE_STAND = "<Version>";` (server.go, handleNeuladenJS) — das ist die Fassung, mit der diese Seite geladen
// wurde. Alle 15 s fragt die Datei /api/display; meldet der Dienst eine andere Version, lädt die Seite neu — aber nicht
// während eines Alarms (Totmann quittieren, Kamera, Kurs), einer laufenden Aufnahme, 60 s nach einer Berührung oder
// wenn der Dienst nicht antwortet (dann beim nächsten Mal). Höchstens einmal je 10 Min. (Schutz gegen eine Schleife).
// ⚠️ Zeilen ohne Semikolon vor einer Klammer brechen diese Seiten (ASI-Falle) — hier endet jede Anweisung mit „;“.
(function (w) {
  var PRUEFEN_MS = 15000, RUHE_MS = 60000, SPERRE_MS = 10 * 60000, SPERRE_KEY = 'bw_neu_geladen';

  // Rein (geprüft in server/test/bordgeraet-neuladen.test.js): soll die Seite jetzt neu laden?
  function sollNeuladen(stand, s, jetzt, letzteBedienung, zuletztNeu) {
    if (!stand || !s || !s.version || s.version === stand) return false;
    if (s.camera_hazard || s.alarm_state === 'alarm' || s.alarm_state === 'acked' || s.sifa_deadman_active) return false;
    if (s.off_state === 'alarm' && !s.ruhe) return false;
    if (s.aufnahme && (s.aufnahme.laeuft || s.aufnahme.speichert)) return false;
    if (letzteBedienung && jetzt - letzteBedienung < RUHE_MS) return false;
    if (zuletztNeu && jetzt - zuletztNeu < SPERRE_MS) return false;
    return true;
  }

  var letzteBedienung = 0;
  function bedient() { letzteBedienung = Date.now(); }

  function zuletztNeu() {
    try { return Number(w.sessionStorage.getItem(SPERRE_KEY)) || 0; } catch (e) { return 0; }
  }

  async function pruefen() {
    var stand = typeof w.KAI_SEITE_STAND === 'string' ? w.KAI_SEITE_STAND : '';
    if (!stand) return false;
    var token = '';
    try { token = new URLSearchParams(w.location.search).get('token') || ''; } catch (e) { token = ''; }
    var s = null;
    try {
      var r = await w.fetch('/api/display' + (token ? ('?token=' + encodeURIComponent(token)) : ''), { cache: 'no-store' });
      if (!r.ok) return false;
      s = await r.json();
    } catch (e) { return false; }
    var jetzt = Date.now();
    if (!sollNeuladen(stand, s, jetzt, letzteBedienung, zuletztNeu())) return false;
    try { w.sessionStorage.setItem(SPERRE_KEY, String(jetzt)); } catch (e) { /* ohne Speicher: trotzdem neu laden */ }
    w.location.reload();
    return true;
  }

  w.kaiSeiteNeuladen = { sollNeuladen: sollNeuladen, pruefen: pruefen, bedient: bedient };
  if (w.document && w.document.addEventListener) {
    ['pointerdown', 'touchstart', 'keydown', 'wheel'].forEach(function (art) {
      w.document.addEventListener(art, bedient, { passive: true, capture: true });
    });
  }
  if (typeof w.setInterval === 'function') w.setInterval(pruefen, PRUEFEN_MS);
})(window);
