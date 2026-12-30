#include <stdint.h>
#include <stddef.h>

/* Writes one "ID name\n" line per process. Returns the size of the whole list,
 * which was cut off when it exceeds the capacity, or -1 when the system does
 * not give one. */

#if defined(__APPLE__) || defined(_WIN32)
#include <stdio.h>
#include <string.h>

static void append_process(uint8_t *output, size_t capacity, size_t *used, long pid, const char *name)
{
    char line[512];
    int length = snprintf(line, sizeof(line), "%ld %s\n", pid, name);
    if (length < 0) return;
    if ((size_t)length >= sizeof(line)) length = sizeof(line) - 1;
    for (int index = 0; index < length - 1; index++)
        if (line[index] == '\n' || line[index] == '\r') line[index] = ' ';
    line[length - 1] = '\n';
    if (*used <= capacity && (size_t)length <= capacity - *used) memcpy(output + *used, line, (size_t)length);
    *used += (size_t)length;
}
#endif

#if defined(__APPLE__)
#include <errno.h>
#include <stdlib.h>
#include <sys/sysctl.h>

int64_t engine_processes(uint8_t *output, size_t capacity)
{
    int name[] = {CTL_KERN, KERN_PROC, KERN_PROC_ALL};
    struct kinfo_proc *rows = NULL;
    size_t size = 0;
    /* The list can grow between asking for its size and reading it. */
    for (;;) {
        if (sysctl(name, 3, NULL, &size, NULL, 0) != 0) return -1;
        size += size / 8 + 16 * sizeof(*rows);
        rows = malloc(size);
        if (!rows) return -1;
        if (sysctl(name, 3, rows, &size, NULL, 0) == 0) break;
        int failure = errno;
        free(rows);
        if (failure != ENOMEM && failure != EINTR) return -1;
    }

    size_t used = 0;
    for (size_t index = 0; index < size / sizeof(*rows); index++) {
        char command[sizeof(rows[index].kp_proc.p_comm) + 1] = {0};
        memcpy(command, rows[index].kp_proc.p_comm, sizeof(rows[index].kp_proc.p_comm));
        append_process(output, capacity, &used, (long)rows[index].kp_proc.p_pid, command);
    }
    free(rows);
    return (int64_t)used;
}

#elif defined(_WIN32)
#include <windows.h>
#include <tlhelp32.h>

int64_t engine_processes(uint8_t *output, size_t capacity)
{
    HANDLE list = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
    if (list == INVALID_HANDLE_VALUE) return -1;
    PROCESSENTRY32W entry = {.dwSize = sizeof(entry)};
    size_t used = 0;
    BOOL found = Process32FirstW(list, &entry);
    while (found) {
        char command[MAX_PATH * 3 + 1] = {0};
        WideCharToMultiByte(CP_UTF8, 0, entry.szExeFile, -1, command, sizeof(command) - 1, NULL, NULL);
        append_process(output, capacity, &used, (long)entry.th32ProcessID, command);
        found = Process32NextW(list, &entry);
    }
    DWORD ended = GetLastError();
    CloseHandle(list);
    return ended == ERROR_NO_MORE_FILES ? (int64_t)used : -1;
}

#else
int64_t engine_processes(uint8_t *output, size_t capacity)
{
    (void)output;
    (void)capacity;
    return 0;
}
#endif
