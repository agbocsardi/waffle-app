//
//  WaffleBridging.h
//  Declarations Swift cannot see on its own.
//
//  The C resolver API (`res_9_ninit` and friends) lives in libresolv, which the
//  Darwin module does not import, so it reaches Swift through this header. It is
//  one static inline function rather than a compiled .c file because that is the
//  whole of it.
//

#import <Foundation/Foundation.h>
// Before resolv.h: it declares the v6 member of res_sockaddr_union only when
// IN6ADDR_ANY_INIT is already visible, and this header needs that member.
#import <arpa/inet.h>
#import <netdb.h>
#import <resolv.h>
#import <string.h>

/// The nameservers the OS has configured, as the comma-separated list of numeric
/// addresses `MobileSetDNSServers` takes (spec/oauth.md §4).
///
/// An iOS app has no other way to ask. `/etc/resolv.conf` is not guaranteed to
/// exist, and where it does it is the macOS one, which a stock Mac fills with a
/// notice and no `nameserver` lines; either way Go's pure Go TXT client, the only
/// path to a `_atproto` record, ends up on a loopback stub. The stub resolver's
/// own configuration is the one the system would use, so that is what this reads.
///
/// Returns an empty string when nothing is configured, which clears the core's
/// override and leaves it on the system resolver.
static inline NSString *WaffleDeviceDNSServers(void) {
    struct __res_state state;
    memset(&state, 0, sizeof(state));
    if (res_9_ninit(&state) != 0) {
        return @"";
    }
    union res_sockaddr_union servers[MAXNS];
    int count = res_9_getservers(&state, servers, MAXNS);
    res_9_nclose(&state);
    if (count <= 0) {
        return @"";
    }

    NSMutableArray<NSString *> *addresses = [NSMutableArray arrayWithCapacity:(NSUInteger)count];
    for (int i = 0; i < count; i++) {
        const struct sockaddr *address;
        socklen_t length;
        if (servers[i].sin.sin_family == AF_INET6) {
            address = (const struct sockaddr *)&servers[i].sin6;
            length = sizeof(servers[i].sin6);
        } else {
            address = (const struct sockaddr *)&servers[i].sin;
            length = sizeof(servers[i].sin);
        }
        char host[NI_MAXHOST] = {0};
        if (getnameinfo(address, length, host, sizeof(host), NULL, 0, NI_NUMERICHOST) != 0) {
            continue;
        }
        [addresses addObject:@(host)];
    }
    return [addresses componentsJoinedByString:@","];
}
