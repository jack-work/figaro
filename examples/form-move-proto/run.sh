#!/usr/bin/env bash
# GREEN (R1 five times for the fence distribution), then RED (every row must fail for its break)
set -u
echo "### GREEN"; python3 form_move_proto.py --rows R1,R1,R1,R1,R1,R2,R3,R4,R5; g=$?
echo "### RED"; python3 form_move_proto.py --red; r=$?
echo "### green_rc=$g red_rc=$r"
[ $g = 0 ] && [ $r = 0 ]
