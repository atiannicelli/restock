//go:build darwin && cgo

#include <arpa/inet.h>
#include <dns_sd.h>
#include <stdint.h>
#include "_cgo_export.h"

static void DNSSD_API rsServiceReply(DNSServiceRef ref, DNSServiceFlags flags, DNSServiceErrorType err,
                                     const char *name, const char *regtype, const char *domain, void *ctx) {
	goServiceReply((uintptr_t)ctx, (int)err, (char *)name);
}

static void DNSSD_API rsRecordReply(DNSServiceRef ref, DNSRecordRef rec, DNSServiceFlags flags,
                                    DNSServiceErrorType err, void *ctx) {
	goRecordReply((uintptr_t)ctx, (int)err);
}

int rsRegisterService(DNSServiceRef conn, DNSServiceRef *out, const char *name, const char *type, uint16_t port,
                      const void *txt, uint16_t txtLen, uintptr_t ctx) {
	DNSServiceRef ref = conn;
	DNSServiceErrorType err = DNSServiceRegister(&ref, kDNSServiceFlagsShareConnection, kDNSServiceInterfaceIndexAny,
	                                             name, type, NULL, NULL, htons(port), txtLen, txt, rsServiceReply,
	                                             (void *)ctx);
	if (err == kDNSServiceErr_NoError) {
		*out = ref;
	}
	return err;
}

int rsRegisterRecord(DNSServiceRef conn, DNSRecordRef *out, uint32_t ifIndex, const char *fullname, uint16_t rrtype,
                     uint16_t rdlen, const void *rdata, uint32_t ttl, uintptr_t ctx) {
	return DNSServiceRegisterRecord(conn, out, kDNSServiceFlagsUnique, ifIndex, fullname, rrtype, kDNSServiceClass_IN,
	                                rdlen, rdata, ttl, rsRecordReply, (void *)ctx);
}
