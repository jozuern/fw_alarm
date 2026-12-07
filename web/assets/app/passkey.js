// Passkeys im Browser (FW.passkey, Passkey-Spec §12): Anmeldeseite (Knopf
// „Mit Passkey anmelden“, Optionen vorab holen, Meldungen) und die zwei
// Schritte der Anlage unter Einstellungen → Konto → Passkeys. Klassisches
// Skript ohne Preact, wie die übrigen Dateien unter assets/app/.
//
// Noch ein Platzhalter: Die Anmeldeseite lädt die Datei schon (mit ?v=),
// ihren Inhalt bekommt sie in einem späteren Schritt.
window.FW = window.FW || {};
