/* Folder browsing works from open directory handles, so that a folder swapped for
 * a link between a check and its use cannot lead outside an approved location. */
#if defined(__linux__)
#define _GNU_SOURCE
#endif
#include <stddef.h>
#include <stdint.h>

#if defined(__APPLE__) || defined(__linux__)
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#if defined(__APPLE__)
#include <sys/mount.h>
#else
#include <sys/syscall.h>
#endif

#define BROWSE_FOLDER (O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)

static int terminated(const uint8_t *text, size_t length)
{
    return length > 1 && text[length - 1] == 0;
}

int64_t engine_browse_open(const uint8_t *path, size_t length)
{
    if (!terminated(path, length)) return -1;
    return open((const char *)path, BROWSE_FOLDER);
}

int64_t engine_browse_child(int64_t folder, const uint8_t *name, size_t length)
{
    if (!terminated(name, length) || memchr(name, '/', length)) return -1;
    return openat((int)folder, (const char *)name, BROWSE_FOLDER);
}

/* Writes the kind (1 directory, 2 regular file, 0 other), whether the system
 * hides the entry, and its device, file and mount identities. */
int64_t engine_browse_stat(int64_t folder, const uint8_t *name, size_t length, uint64_t *out, size_t count)
{
    struct stat info;
    if (!terminated(name, length) || count < 5) return -1;
    if (fstatat((int)folder, (const char *)name, &info, AT_SYMLINK_NOFOLLOW) != 0) return -1;
    out[0] = S_ISDIR(info.st_mode) ? 1 : S_ISREG(info.st_mode) ? 2 : 0;
    out[2] = (uint64_t)info.st_dev;
    out[3] = (uint64_t)info.st_ino;
#if defined(__APPLE__)
    out[1] = (info.st_flags & (UF_HIDDEN | SF_RESTRICTED)) != 0;
    out[4] = (uint64_t)info.st_dev;
#else
    /* A bind mount keeps the device number, so Linux needs the mount identity.
     * The struct is read by offset because old headers lack the field. */
    uint64_t extended[32] = {0};
    uint32_t mask;
    out[1] = 0;
    if (syscall(SYS_statx, (int)folder, (const char *)name, AT_SYMLINK_NOFOLLOW, 0x1000u, extended) != 0) return -1;
    memcpy(&mask, extended, sizeof(mask));
    if (!(mask & 0x1000u)) return -1;
    out[4] = extended[18];
#endif
    return 0;
}

int64_t engine_browse_list(int64_t folder)
{
    /* A new handle starts at the first entry whatever was read before. */
    int copy = openat((int)folder, ".", BROWSE_FOLDER);
    if (copy < 0) return -1;
    DIR *listing = fdopendir(copy);
    if (!listing) {
        close(copy);
        return -1;
    }
    return (int64_t)(intptr_t)listing;
}

/* Returns the length of the next name, 0 at the end, or -1. */
int64_t engine_browse_next(int64_t listing, uint8_t *out, size_t capacity)
{
    for (;;) {
        errno = 0;
        struct dirent *entry = readdir((DIR *)(intptr_t)listing);
        if (!entry) return errno ? -1 : 0;
        if (!strcmp(entry->d_name, ".") || !strcmp(entry->d_name, "..")) continue;
        size_t length = strlen(entry->d_name);
        if (length == 0 || length > capacity) return -1;
        memcpy(out, entry->d_name, length);
        return (int64_t)length;
    }
}

void engine_browse_end(int64_t listing)
{
    closedir((DIR *)(intptr_t)listing);
}

void engine_browse_close(int64_t folder)
{
    close((int)folder);
}

/* Writes the disk device of a local volume that Finder shows, mounted exactly at
 * the path. Linux reads the same facts from /proc and /sys instead. */
int64_t engine_browse_device(int64_t folder, const uint8_t *path, size_t length, uint8_t *out, size_t capacity)
{
#if defined(__APPLE__)
    struct statfs volume;
    if (!terminated(path, length) || fstatfs((int)folder, &volume) != 0) return -1;
    if (!(volume.f_flags & MNT_LOCAL) || (volume.f_flags & MNT_DONTBROWSE)) return -1;
    if (strcmp(volume.f_mntonname, (const char *)path) || strncmp(volume.f_mntfromname, "/dev/disk", 9)) return -1;
    size_t used = strlen(volume.f_mntfromname);
    if (used > capacity) return -1;
    memcpy(out, volume.f_mntfromname, used);
    return (int64_t)used;
#else
    (void)folder;
    (void)path;
    (void)length;
    (void)out;
    (void)capacity;
    return -1;
#endif
}

#else
/* Without directory handles no location can be approved. */
int64_t engine_browse_open(const uint8_t *path, size_t length) { (void)path; (void)length; return -1; }
int64_t engine_browse_child(int64_t folder, const uint8_t *name, size_t length) { (void)folder; (void)name; (void)length; return -1; }
int64_t engine_browse_stat(int64_t folder, const uint8_t *name, size_t length, uint64_t *out, size_t count) { (void)folder; (void)name; (void)length; (void)out; (void)count; return -1; }
int64_t engine_browse_list(int64_t folder) { (void)folder; return -1; }
int64_t engine_browse_next(int64_t listing, uint8_t *out, size_t capacity) { (void)listing; (void)out; (void)capacity; return -1; }
void engine_browse_end(int64_t listing) { (void)listing; }
void engine_browse_close(int64_t folder) { (void)folder; }
int64_t engine_browse_device(int64_t folder, const uint8_t *path, size_t length, uint8_t *out, size_t capacity) { (void)folder; (void)path; (void)length; (void)out; (void)capacity; return -1; }
#endif
