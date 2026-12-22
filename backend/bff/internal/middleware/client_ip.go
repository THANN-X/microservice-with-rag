package middleware

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/gofiber/fiber/v2"
)

// TrustedProxies คือ IP / ช่วง IP ของ reverse proxy ที่เรายอมเชื่อ X-Forwarded-For ที่มันส่งมา
// ว่าง = ไม่เชื่อ header จากใครเลย ใช้ IP ของ connection ตรงๆ
type TrustedProxies []netip.Prefix

// ParseTrustedProxies อ่านค่าแบบ "10.0.0.5, 172.16.0.0/12"
// WHY คืน error แทนข้ามตัวที่ผิด (Fiber แค่ log warning)? พิมพ์ผิดแล้ว start ผ่าน
//
//	ผู้ใช้ทุกคนจะถูกนับเป็น IP ของ proxy คนเดียวกัน แล้วแชทตันโดยไม่มี error ให้เห็น
func ParseTrustedProxies(s string) (TrustedProxies, error) {
	var out TrustedProxies
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(part); err == nil {
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("%q is not an IP address or CIDR range", part)
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

func (t TrustedProxies) contains(addr netip.Addr) bool {
	for _, prefix := range t {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// ClientIP หา IP ของผู้ใช้จริง ทั้งตอนต่อตรงและตอนอยู่หลัง reverse proxy
//
// How: X-Forwarded-For คือรายการที่ proxy แต่ละตัวเติม "IP ที่ต่อเข้ามาหาฉัน" ไว้ทางขวาสุด
//
//	X-Forwarded-For: 1.1.1.1, 203.0.113.7     peer (connection จริง) = 172.18.0.1
//	                 ^ผู้ใช้พิมพ์เองได้  ^proxy ของเราเติม             ^ proxy ของเรา
//
//	→ เดินจากขวาไปซ้าย เริ่มที่ peer ข้ามตัวที่เป็น proxy ของเรา ตัวแรกที่ไม่ใช่คือผู้ใช้จริง
//
// WHY ไม่ใช้ c.IP() + ProxyHeader ของ Fiber v2.52? มันหยิบตัว "ซ้ายสุด" ซึ่งเป็นค่าที่ผู้ใช้ปลอมได้
// ถ้า proxy เป็นแบบเติมต่อท้าย (nginx) และอ่านแค่ header บรรทัดแรก ทั้งที่ proxy บางตัว (HAProxy) เพิ่มเป็นบรรทัดใหม่
func (t TrustedProxies) ClientIP(c *fiber.Ctx) netip.Addr {
	client, ok := netip.AddrFromSlice(c.Context().RemoteIP())
	if !ok {
		return netip.Addr{}
	}
	client = client.Unmap()

	var hops []string
	for _, line := range c.Context().Request.Header.PeekAll(fiber.HeaderXForwardedFor) {
		hops = append(hops, strings.Split(string(line), ",")...)
	}

	for i := len(hops) - 1; i >= 0 && t.contains(client); i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			// อ่านไม่ออก = เชื่ออะไรที่อยู่ทางซ้ายต่อไม่ได้แล้ว หยุดที่ตัวล่าสุดที่รู้แน่
			break
		}
		client = addr.Unmap()
	}
	return client
}
