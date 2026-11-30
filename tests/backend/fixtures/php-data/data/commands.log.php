<?php http_response_code(404); exit; ?>
{"event":"created","command":{"id":5,"type":"TEST","state":"pending","created_at":1794902400,"created_by":"admin"},"log_at":1794902400}
{"event":"cancelled","command":{"id":5,"type":"TEST","state":"cancelled","created_at":1794902400,"created_by":"admin","cancelled_at":1794902430,"cancelled_by":"admin"},"log_at":1794902430}
{"event":"created","command":{"id":6,"type":"ALARM","state":"pending","created_at":1794902500,"created_by":"admin","demo_changed_at":1794902350},"log_at":1794902500}
{"event":"late_ack","id":6,"result":"executed","type":"ALARM","log_at":1794902600}
{"event":"key_renamed","by":"admin","label":"Carla Muster","old_label":"Carla","key":"carl...","log_at":1794902700}
{"event":"key_replaced","by":"admin","label":"Bert Beispiel","key":"bert...","old_key":"bxyz...","log_at":1794902800}
{"event":"key_phone_changed","by":"admin","label":"Anna Probe","log_at":1794902900}
{"event":"key_token_renewed","by":"admin","label":"Anna Probe","log_at":1794903000}
{"event":"key_mute_volume","by":"admin","label":"Dieter Dauer","volume":2,"log_at":1794903100}
{"event":"key_mute_permanent","by":"admin","label":"Dieter Dauer","permanent":true,"source":"dashboard","log_at":1794903200}
{"event":"key_test","by":"admin","label":"Emil \u00dcmlaut-Test","ok":true,"log_at":1794903300}
{"event":"notify_changed","by":"admin","type":"box_offline","key":"level","label":"Box offline / wieder online","value":"timeSensitive","log_at":1794903400}
{"event":"setting_changed","by":"admin","key":"mute_max_seconds","value":14400,"log_at":1794903500}
{"event":"box_restart","device_id":"fw-box-1","reason":"task_wdt","log_at":1794903600}
{"event":"nas_alarm_started","by":"admin","demo":false,"log_at":1794903700}
{"event":"nas_alarm","by":"admin","ok":true,"demo":false,"message":"Alarm an 5 von 5 Empfaengern gesendet.","results":[],"log_at":1794903701}
{"event":"false_alarm_started","by":"admin","demo":false,"log_at":1794903800}
{"event":"false_alarm","by":"admin","ok":true,"demo":false,"message":"Entwarnung an 5 von 5 Empfaengern gesendet.","results":[],"log_at":1794903801}
{"event":"nas_web_failed","step":"write","log_at":1794903900}
{"event":"nas_web_recovered","minutes":30,"log_at":1794905700}
{"event":"watcher_silent","minutes":61,"log_at":1794906400}
{"event":"watcher_recovered","minutes":90,"log_at":1794908200}
{"event":"relay_alarm","device_id":"fw-box-1","info":"20.11. 08:12","source":"relay","log_at":1795158700}
{"event":"created","command":{"id":7,"type":"TEST","state":"pending","created_at":1795161000,"created_by":"admin"},"log_at":1795161000}
{"event":"delivered","command":{"id":7,"type":"TEST","state":"delivered","created_at":1795161000,"created_by":"admin","delivered_at":1795161010,"delivered_to":"fw-box-1"},"log_at":1795161010}
