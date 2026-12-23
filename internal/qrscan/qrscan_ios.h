#ifndef nexterm_qrscan_ios_h
#define nexterm_qrscan_ios_h

#include <stdbool.h>

// Each opened scan ends with one nextermQRScanFinished call (qrscan_ios.go) carrying its id, unless it is closed first.
void nx_qr_scan_open(long long scan_id, const char *hint, const char *cancel, const char *unavailable);
void nx_qr_scan_close(long long scan_id);
bool nx_qr_open_settings(void);

#endif
