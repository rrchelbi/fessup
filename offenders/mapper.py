#!/usr/bin/env python3
"""Writes to its file only through a shared memory mapping, like a database:
the file never grows and no file offset moves. fessup finds it as a mem row."""
import mmap
import os
import sys
import time

SIZE = 1 << 20

path = sys.argv[1] if len(sys.argv) == 2 else sys.exit("usage: mapper.py <file>")
fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o644)
os.ftruncate(fd, SIZE)
mem = mmap.mmap(fd, SIZE, mmap.MAP_SHARED)
os.close(fd)

i = 0
while True:
    mem[i % SIZE] = ord("x")
    i += 1
    time.sleep(0.01)
