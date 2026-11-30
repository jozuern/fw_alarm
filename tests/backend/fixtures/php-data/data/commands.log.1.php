<?php http_response_code(404); exit; ?>
{"event":"created","command":{"id":3,"type":"TEST","state":"pending","created_at":1791705600,"created_by":"admin"},"log_at":1791705600}
{"event":"delivered","command":{"id":3,"type":"TEST","state":"delivered","created_at":1791705600,"created_by":"admin","delivered_at":1791705605,"delivered_to":"fw-box-1"},"log_at":1791705605}
{"event":"acked","command":{"id":3,"type":"TEST","state":"acked","created_at":1791705600,"created_by":"admin","delivered_at":1791705605,"delivered_to":"fw-box-1","acked_at":1791705609,"ack_result":"executed","ack_message":"","acked_by":"fw-box-1"},"log_at":1791705609}
{"event":"demo_enabled","by":"admin","label":"Anna Probe","log_at":1791705660}
{"event":"nas_alarm_started","by":"admin","log_at":1791705720}
{"event":"nas_alarm","by":"admin","ok":true,"message":"DEMO-MODUS: Alarm an 1 von 1 Empfaengern gesendet.","results":[{"key":"anna...","ok":true,"code":200}],"log_at":1791705721}
{"event":"demo_disabled","by":"admin","label":"Anna Probe","log_at":1791705900}
{"event":"demo_repaired","log_at":1791706000}
{"event":"key_added","by":"admin","label":"Emil \u00dcmlaut-Test","key":"emil...","log_at":1791706100}
{"event":"key_removed","by":"admin","label":"Fritz Weg","key":"frit...","log_at":1791706200}
{"event":"key_muted","by":"Kurzbefehl","label":"Carla Mus
{"event":"key_muted","by":"Kurzbefehl","label":"Carla Muster","key":"carl...","source":"link","log_at":1791706300}
{"event":"key_unmuted","by":"Sicherheitsnetz","label":"Carla Muster","key":"carl...","source":"auto","log_at":1791706400}
{"event":"relay_alarm","device_id":"fw-box-1","info":"01.10. 14:03","log_at":1791706500}
{"event":"box_offline","log_at":1791706600}
{"event":"box_recovered","log_at":1791707100}
{"event":"expired","command":{"id":4,"type":"TEST","state":"expired","created_at":1791707600,"created_by":"admin","expired_at":1791708000},"log_at":1791708000}
