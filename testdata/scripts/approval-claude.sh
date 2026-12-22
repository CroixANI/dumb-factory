#!/bin/sh
echo launched >> "$EVENTS"
echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}'
