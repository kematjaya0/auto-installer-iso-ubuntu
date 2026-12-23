#!/usr/bin/env python3
"""Menjalankan perintah di pty, menjawab prompt password polkit, dan opsional
menjalankan perintah lokal saat sebuah teks muncul (untuk mencabut USB virtual).

Pakai: ssh-pty.py [--on TEKS --run PERINTAH] -- ssh -tt ...
Password dibaca dari env VM_PASSWORD."""
import os, pty, select, subprocess, sys, time

args = sys.argv[1:]
trigger = hook = None
while args[0] != '--':
    name, value = args[0], args[1]
    if name == '--on':
        trigger = value.encode()
    elif name == '--run':
        hook = value
    args = args[2:]
command = args[1:]

pid, fd = pty.fork()
if pid == 0:
    os.execvp(command[0], command)

seen, answered, deadline = b'', 0, time.time() + 600
while True:
    if time.time() > deadline:
        os.kill(pid, 9)
        print('\nRESULT TIMEOUT', flush=True)
        break
    if not select.select([fd], [], [], 1)[0]:
        continue
    try:
        data = os.read(fd, 4096)
    except OSError:
        break
    if not data:
        break
    sys.stdout.buffer.write(data)
    sys.stdout.flush()
    seen += data
    if seen.count(b'Password:') > answered:
        answered += 1
        time.sleep(0.5)
        os.write(fd, os.environ['VM_PASSWORD'].encode() + b'\n')
    if trigger and trigger in seen:
        trigger = None
        print('\n[hook] ' + hook, flush=True)
        subprocess.run(hook, shell=True, check=True)
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
