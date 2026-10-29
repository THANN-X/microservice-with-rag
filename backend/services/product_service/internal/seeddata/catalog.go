// Package seeddata รวมชุดข้อมูลสินค้าตัวอย่าง (ชื่อ / คำอธิบาย / รูป) ไว้ที่เดียว
//
// WHY แยกออกมาเป็น package แทนที่จะฝังไว้ใน cmd/seed?
//   - cmd/seed (สร้างข้อมูลใหม่ทั้งชุด) กับ cmd/fiximages (ซ่อมข้อมูลเดิมที่อยู่ใน DB แล้ว)
//     ต้องใช้ชุดเดียวกัน ถ้าแยกกันเขียนจะหลุดกันเมื่อแก้ทีหลัง
//   - รูปทุก URL ในไฟล์นี้ถูกเปิดดูภาพจริงแล้วว่า "ตรงกับชื่อสินค้า" และยัง live อยู่ (ไม่ 404)
//     ถ้าจะเพิ่มรูปใหม่ ให้เปิดดูภาพก่อนเสมอ อย่าเดาจาก URL
package seeddata

import (
	"fmt"
	"strings"
)

// Item คือสินค้า 1 แบบในแคตตาล็อกตัวอย่าง
//
// NameFmt ใช้ %s เพื่อแทรกชื่อแบรนด์ตอน runtime (แบรนด์ถูกสุ่มตอน seed)
// ส่วน Description เป็นข้อความสำเร็จรูป ไม่แทรกชื่อสินค้าซ้ำ เพราะหน้าเว็บแสดงชื่อไว้เหนือคำอธิบายอยู่แล้ว
type Item struct {
	Key         string   // รหัสอ้างอิงภายใน ใช้ map ชื่อสินค้าเดิมใน DB มาที่ item นี้
	NameFmt     string   // %s = ชื่อแบรนด์
	Description string   // คำอธิบายเฉพาะของสินค้าชิ้นนี้
	CatSlug     string   // category slug ปลายทาง
	Images      []string // รูปที่ตรวจแล้วว่าตรงกับ NameFmt
}

// Name ประกอบชื่อสินค้าให้สมบูรณ์จากแบรนด์ที่ส่งเข้ามา
func (i Item) Name(brand string) string { return fmt.Sprintf(i.NameFmt, brand) }

// ImageFor เลือกรูปจาก pool แบบ deterministic ตาม seed (ปกติใช้ product ID)
// WHY ไม่สุ่ม? → รันซ้ำแล้วได้ผลเดิม ทำให้ fixup ที่รันหลายรอบไม่สร้าง event ที่เปลี่ยนรูปไปมา
func (i Item) ImageFor(seed uint) []string {
	if len(i.Images) == 0 {
		return nil
	}
	return []string{i.Images[int(seed)%len(i.Images)]}
}

// unsplash ประกอบ URL รูปจาก photo ID (w=500 เท่าของเดิมที่ frontend ใช้อยู่)
func unsplash(photoID string) string {
	return "https://images.unsplash.com/photo-" + photoID + "?w=500&auto=format&fit=crop"
}

// ชุดรูปแยกตามชนิดสินค้า — ตรวจด้วยตาแล้วทุกใบ
var (
	imgPhones = []string{
		unsplash("1511707171634-5f897ff02aa9"), // iPhone วางข้างแล็ปท็อป
		unsplash("1598327105666-5b89351aff97"), // มือถือจอเต็ม หน้า home screen
		unsplash("1580910051074-3eb694886505"), // มือถือวางบนผ้าขาว
		unsplash("1573148195900-7845dcb9b127"), // มือถือหลายเครื่องในมือ
	}
	imgLaptops = []string{
		unsplash("1531297484001-80022131f5a1"), // แล็ปท็อปเปิดจอในที่มืด
		unsplash("1484788984921-03950022c9ef"), // แล็ปท็อปบนโต๊ะไม้พร้อมกาแฟ
		unsplash("1517336714731-489689fd1ca8"), // แล็ปท็อปไฟม่วง
		unsplash("1541807084-5c52b6b3adef"),    // แล็ปท็อปบนโต๊ะทำงาน
		unsplash("1611186871348-b1ce696e52c9"), // แล็ปท็อปสีเงินพื้นหลังสตูดิโอ
	}
	imgHeadphones = []string{
		unsplash("1505740420928-5e560c06d30e"), // หูฟังครอบหูพื้นเหลือง
		unsplash("1583394838336-acd977736f90"), // หูฟังครอบหูพื้นขาว
		unsplash("1546435770-a3e426bf472b"),    // หูฟัง ANC วางข้างคีย์บอร์ด
		unsplash("1484704849700-f032a568e944"), // หูฟังครอบหูสีน้ำตาล
	}
	imgEarbuds = []string{
		unsplash("1572569511254-d8f925fe2cbb"), // หูฟัง TWS พร้อมเคส
		unsplash("1590658268037-6bf12165a8df"), // เคสหูฟัง TWS หลายสี
	}
	imgSpeakers = []string{
		unsplash("1608043152269-423dbba4e7e1"), // ลำโพงบลูทูธทรงกระบอก
		unsplash("1589003077984-894e133dabab"), // ลำโพงบลูทูธมีไฟ RGB
	}
	imgTees = []string{
		unsplash("1521572163474-6864f9cf17ab"), // เสื้อยืดขาวสวมใส่
		unsplash("1576566588028-4147f3842f27"), // เสื้อยืดสกรีนลาย
		unsplash("1618354691373-d851c5c3a990"), // เสื้อยืดดำแขวนไม้แขวน
	}
	imgJeans = []string{
		unsplash("1542272604-787c3835535d"),    // ยีนส์พับวางเรียง
		unsplash("1602293589930-45aad59ba3ab"), // ยีนส์แขวนไม้แขวน
	}
	imgHoodies = []string{
		unsplash("1556821840-3a63f95609a7"),    // ฮู้ดเทาสวมใส่
		unsplash("1578768079052-aa76e52ff62e"), // ฮู้ดสีน้ำตาลสวมใส่
	}
)

// Catalog คือสินค้าทั้งหมดที่ seeder สุ่มหยิบไปสร้าง
// ทุก item รูปตรงกับชื่อ ไม่ได้แชร์รูปรวมของทั้งหมวดเหมือนเดิม
var Catalog = []Item{
	// ---------- smartphones ----------
	{
		Key: "phone-x", CatSlug: "smartphones",
		NameFmt:     "สมาร์ทโฟน %s รุ่น โฟน X",
		Description: "หน้าจอ AMOLED 6.7 นิ้ว รีเฟรชเรต 120Hz พร้อมชิปประมวลผลรุ่นใหม่และกล้องกลางคืนที่เก็บรายละเอียดได้คมชัด",
		Images:      []string{imgPhones[0]},
	},
	{
		Key: "phone-z", CatSlug: "smartphones",
		NameFmt:     "สมาร์ทโฟน %s รุ่น โฟน Z",
		Description: "ตัวเครื่องบางเบาจับถนัดมือ แบตเตอรี่ 5,000mAh รองรับชาร์จเร็ว และระบบ AI ช่วยจัดการแบตเตอรี่ให้ใช้งานได้ยาวข้ามวัน",
		Images:      []string{imgPhones[1]},
	},
	{
		Key: "phone-lite", CatSlug: "smartphones",
		NameFmt:     "สมาร์ทโฟน %s รุ่น สมาร์ท ไลท์",
		Description: "สมาร์ทโฟนรุ่นเริ่มต้นที่ให้มาครบ ทั้งจอใหญ่ กล้องคู่ และแบตอึด ในราคาที่เข้าถึงง่าย เหมาะกับการใช้งานประจำวัน",
		Images:      []string{imgPhones[2]},
	},
	{
		Key: "phone-max", CatSlug: "smartphones",
		NameFmt:     "สมาร์ทโฟน %s รุ่น พิกเซล แมกซ์",
		Description: "เรือธงกล้องเทพ ระบบกล้อง 3 ตัวพร้อมเลนส์เทเลโฟโต้ ถ่ายวิดีโอ 4K กันสั่นระดับโปร และหน่วยความจำสูงสุด 512GB",
		Images:      []string{imgPhones[3]},
	},
	{
		Key: "phone-note", CatSlug: "smartphones",
		NameFmt:     "สมาร์ทโฟน %s รุ่น โน้ต อัลตร้า",
		Description: "จอใหญ่พร้อมปากกาสไตลัสในตัว เหมาะกับการจดงานและวาดภาพ พร้อมลำโพงคู่สเตอริโอและระบบระบายความร้อนแบบ Vapor Chamber",
		Images:      []string{imgPhones[1]},
	},
	{
		Key: "phone-fold", CatSlug: "smartphones",
		NameFmt:     "สมาร์ทโฟน %s รุ่น โฟลด์ V",
		Description: "สมาร์ทโฟนจอพับที่กางออกเป็นจอใหญ่ระดับแท็บเล็ต รองรับมัลติทาสก์หลายหน้าต่างพร้อมกัน บานพับทนทานผ่านการทดสอบพับกว่าสองแสนครั้ง",
		Images:      []string{imgPhones[0]},
	},

	// ---------- laptops ----------
	{
		Key: "laptop-book-pro", CatSlug: "laptops",
		NameFmt:     "แล็ปท็อป %s รุ่น บุ๊ค โปร",
		Description: "แล็ปท็อปสายทำงานหนัก ชิปเซ็ตรุ่นล่าสุด แรม 16GB จอสี Retina ครอบคลุม DCI-P3 เหมาะกับงานตัดต่อและงานกราฟิก",
		Images:      []string{imgLaptops[4]},
	},
	{
		Key: "laptop-airbook", CatSlug: "laptops",
		NameFmt:     "แล็ปท็อป %s รุ่น แอร์บุ๊ค",
		Description: "บางเบาเพียง 1.2 กิโลกรัม พกใส่กระเป๋าได้ทั้งวัน แบตเตอรี่ใช้งานต่อเนื่องได้ถึง 18 ชั่วโมง ไร้พัดลมจึงเงียบสนิท",
		Images:      []string{imgLaptops[3]},
	},
	{
		Key: "laptop-extreme", CatSlug: "laptops",
		NameFmt:     "แล็ปท็อป %s รุ่น โน้ตบุ๊ค เอ็กซ์ทรีม",
		Description: "เกมมิ่งโน้ตบุ๊กจอ 165Hz การ์ดจอแยกประสิทธิภาพสูง พร้อมระบบระบายความร้อนสองพัดลมและคีย์บอร์ด RGB ปรับแต่งได้",
		Images:      []string{imgLaptops[0]},
	},
	{
		Key: "laptop-flex", CatSlug: "laptops",
		NameFmt:     "แล็ปท็อป %s รุ่น เฟล็กซ์ พีซี",
		Description: "พับจอได้ 360 องศา ใช้เป็นแท็บเล็ตก็ได้ รองรับปากกาสไตลัส พร้อมพอร์ตครบทั้ง USB-C และ HDMI",
		Images:      []string{imgLaptops[1]},
	},
	{
		Key: "laptop-creator", CatSlug: "laptops",
		NameFmt:     "แล็ปท็อป %s รุ่น ครีเอเตอร์ โปร",
		Description: "สำหรับสายครีเอเตอร์โดยเฉพาะ จอ OLED ความละเอียดสูงเที่ยงตรงเรื่องสี พร้อม SSD ความเร็วสูงสำหรับไฟล์วิดีโอขนาดใหญ่",
		Images:      []string{imgLaptops[2]},
	},

	// ---------- accessories ----------
	{
		Key: "acc-headphones", CatSlug: "accessories",
		NameFmt:     "%s หูฟังครอบหูไร้สาย",
		Description: "หูฟังครอบหูพร้อมระบบตัดเสียงรบกวน (ANC) ไดรเวอร์ 40 มม. เสียงเบสแน่น ฟองน้ำนุ่มสวมใส่สบาย ใช้งานต่อเนื่องได้ 30 ชั่วโมงต่อการชาร์จหนึ่งครั้ง",
		Images:      imgHeadphones,
	},
	{
		Key: "acc-earbuds", CatSlug: "accessories",
		NameFmt:     "%s หูฟังอินเอียร์ไร้สาย TWS",
		Description: "หูฟังไร้สายตัวจิ๋วน้ำหนักเบา เชื่อมต่อ Bluetooth 5.3 อัตโนมัติเมื่อเปิดเคส กันน้ำระดับ IPX4 พร้อมเคสชาร์จพกพา",
		Images:      imgEarbuds,
	},
	{
		Key: "acc-charger", CatSlug: "accessories",
		NameFmt:     "%s อะแดปเตอร์ชาร์จเร็ว 65W",
		Description: "หัวชาร์จ GaN ขนาดกะทัดรัด จ่ายไฟได้ถึง 65 วัตต์ ชาร์จโน้ตบุ๊กและมือถือได้ในตัวเดียว พร้อมระบบตัดไฟอัตโนมัติเมื่อชาร์จเต็ม",
		Images:      []string{unsplash("1583863788434-e58a36330cf0")}, // อะแดปเตอร์ขาวพร้อมสายชาร์จ
	},
	{
		Key: "acc-powerbank", CatSlug: "accessories",
		NameFmt:     "%s พาวเวอร์แบงค์ 20,000mAh",
		Description: "แบตสำรองความจุ 20,000mAh รองรับชาร์จเร็วสองทาง ชาร์จมือถือได้ราว 4 รอบ ตัวเครื่องอะลูมิเนียมบางพกพาสะดวก",
		Images:      []string{unsplash("1609091839311-d5365f9ff1c5")}, // พาวเวอร์แบงค์ในมือ
	},
	{
		Key: "acc-speaker", CatSlug: "accessories",
		NameFmt:     "%s ลำโพงบลูทูธพกพา",
		Description: "ลำโพงพกพากันน้ำ IPX7 เสียงกระหึ่มรอบทิศทาง แบตใช้งานต่อเนื่อง 12 ชั่วโมง จับคู่สองตัวเป็นระบบสเตอริโอได้",
		Images:      imgSpeakers,
	},
	{
		Key: "acc-mouse", CatSlug: "accessories",
		NameFmt:     "%s เมาส์ไร้สายเงียบพิเศษ",
		Description: "เมาส์ไร้สายคลิกเงียบ เซ็นเซอร์ความละเอียด 4,000 DPI ปรับได้ 4 ระดับ รองรับทั้งดองเกิล USB และ Bluetooth ใช้งานได้นานหลายเดือนต่อถ่านหนึ่งก้อน",
		Images:      []string{unsplash("1615663245857-ac93bb7c39e7")}, // เมาส์ไร้สายสีดำ
	},

	// ---------- menswear ----------
	{
		Key: "men-tee", CatSlug: "menswear",
		NameFmt:     "%s เสื้อยืดคอกลมพรีเมียม",
		Description: "ตัดเย็บจากผ้าฝ้ายคอตตอน 100% เนื้อแน่นไม่ย้วย ทรงตรงใส่สบาย ระบายอากาศดี ซักแล้วไม่หด",
		Images:      imgTees,
	},
	{
		Key: "men-jeans", CatSlug: "menswear",
		NameFmt:     "%s กางเกงยีนส์ทรงสลิมฟิต",
		Description: "ยีนส์ทรงสลิมฟิตผ้ายืดหยุ่น เคลื่อนไหวสบายไม่รัดต้นขา ฟอกสีสวยคงทน ใส่ได้ทั้งวันทำงานและวันสบาย",
		Images:      imgJeans,
	},
	{
		Key: "men-hoodie", CatSlug: "menswear",
		NameFmt:     "%s เสื้อฮู้ดลำลอง",
		Description: "เสื้อฮู้ดผ้าสำลีด้านในนุ่ม ทรงโอเวอร์ไซส์กำลังดี มีกระเป๋าหน้าและเชือกปรับฮู้ด ใส่คลุมได้ทุกฤดู",
		Images:      imgHoodies,
	},
	{
		Key: "men-jacket-leather", CatSlug: "menswear",
		NameFmt:     "%s แจ็คเก็ตหนังไบค์เกอร์",
		Description: "แจ็คเก็ตหนังทรงไบค์เกอร์ ซิปเฉียงคลาสสิก ซับในบุอุ่น ตัดเย็บประณีตทุกตะเข็บ ใส่แล้วดูเท่ทุกลุค",
		Images:      []string{unsplash("1551028719-00167b16eac5")}, // แจ็คเก็ตหนังดำวางบนพื้นขาว
	},
	{
		Key: "men-jacket-bomber", CatSlug: "menswear",
		NameFmt:     "%s แจ็คเก็ตบอมเบอร์",
		Description: "แจ็คเก็ตบอมเบอร์ผ้าร่มน้ำหนักเบา กันลมได้ดี ปลายแขนและชายเสื้อเป็นผ้าริบ ใส่ทับได้ทั้งเสื้อยืดและเชิ้ต",
		Images:      []string{unsplash("1591047139829-d91aecb6caea")}, // แจ็คเก็ตบอมเบอร์สีน้ำตาลแขวนไม้แขวน
	},

	// ---------- womenswear ----------
	{
		Key: "women-tee", CatSlug: "womenswear",
		NameFmt:     "%s เสื้อยืดโอเวอร์ไซส์",
		Description: "เสื้อยืดทรงโอเวอร์ไซส์ผ้าคอตตอนเนื้อนุ่ม ใส่สบายไม่ร้อน แมตช์ได้ทั้งกางเกงยีนส์และกระโปรง",
		Images:      []string{unsplash("1583743814966-8936f5b7be1a"), imgTees[2]},
	},
	{
		Key: "women-jeans", CatSlug: "womenswear",
		NameFmt:     "%s กางเกงยีนส์ทรงบอยเฟรนด์",
		Description: "ยีนส์ทรงบอยเฟรนด์เอวสูง ขาตรงปล่อยสบาย เนื้อผ้ายีนส์แท้ทิ้งตัวสวย ใส่ได้ทุกวัน",
		Images:      []string{unsplash("1541099649105-f69ad21f3246")}, // ยีนส์ทรงบอยเฟรนด์สวมใส่
	},
	{
		Key: "women-shorts", CatSlug: "womenswear",
		NameFmt:     "%s กางเกงขาสั้นยีนส์",
		Description: "กางเกงขาสั้นยีนส์ พับขาแต่งขาด เนื้อผ้ายีนส์ฟอกนุ่มใส่สบาย ทรงปล่อยไม่รัดขา รับกับอากาศร้อนได้ดี",
		Images:      []string{unsplash("1591195853828-11db59a44f6b")}, // กางเกงขาสั้นยีนส์วางพื้นขาว
	},
	{
		Key: "women-joggers", CatSlug: "womenswear",
		NameFmt:     "%s กางเกงคาร์โก้จ็อกเกอร์",
		Description: "กางเกงคาร์โก้ทรงจ็อกเกอร์ ปลายขาจั๊ม มีกระเป๋าข้างใช้งานได้จริง เอวยางยืดพร้อมเชือกผูกปรับได้",
		Images:      []string{unsplash("1552902865-b72c031ac5ea")}, // กางเกงคาร์โก้จ็อกเกอร์สวมใส่
	},
	{
		Key: "women-sweatshirt", CatSlug: "womenswear",
		NameFmt:     "%s เสื้อสเวตเชิ้ตคอกลม",
		Description: "สเวตเชิ้ตคอกลมผ้าสำลีนุ่ม ทรงหลวมกำลังดี สีพื้นแมตช์ง่าย ใส่คลุมช่วงอากาศเย็นได้สบาย",
		Images:      []string{unsplash("1620799140408-edc6dcb6d633")}, // สเวตเชิ้ตขาวจัดวางแบบ flat lay
	},
	{
		Key: "women-jacket", CatSlug: "womenswear",
		NameFmt:     "%s แจ็คเก็ตทรงโอเวอร์ไซส์",
		Description: "แจ็คเก็ตทรงโอเวอร์ไซส์ผ้าคอตตอนหนา มีกระเป๋าหน้าสี่ใบ ใส่คลุมทับเสื้อไหนก็ดูดี กันลมได้ดีในหน้าหนาว",
		Images:      []string{unsplash("1544022613-e87ca75a784a")}, // แจ็คเก็ตโอเวอร์ไซส์สีเขียวขี้ม้าสวมใส่
	},
	{
		Key: "women-trousers", CatSlug: "womenswear",
		NameFmt:     "%s กางเกงขายาวทรงสูท",
		Description: "กางเกงขายาวทรงสูทผ้าทิ้งตัว ขาบานเล็กน้อยช่วยให้ขาดูยาว เอวสูงเก็บทรง ใส่ทำงานหรือออกงานก็เรียบร้อย",
		Images:      []string{unsplash("1580651214613-f4692d6d138f")}, // ชุดเสื้อเชิ้ตขาวกับกางเกงทรงสูท
	},

	// ---------- home & kitchen ----------
	{
		Key: "home-mugset", CatSlug: "home-kitchen",
		NameFmt:     "%s ชุดแก้วเซรามิกมินิมอล",
		Description: "ชุดแก้วเซรามิกเนื้อละเอียดสีขาวเรียบ ทรงป้อมจับถนัดมือ เก็บความร้อนได้ดี เข้าไมโครเวฟและเครื่องล้างจานได้",
		Images:      []string{unsplash("1514228742587-6b1558fcca3d")}, // แก้วเซรามิกขาวบนพื้นขาว
	},
	{
		Key: "home-mug-enamel", CatSlug: "home-kitchen",
		NameFmt:     "%s แก้วมัคเคลือบอินาเมล",
		Description: "แก้วมัคเคลือบอินาเมลทนความร้อน ตัวแก้วแข็งแรงไม่บุบง่าย เหมาะทั้งใช้ในบ้านและพกไปแคมป์ปิ้ง",
		Images:      []string{unsplash("1572119865084-43c285814d63")}, // แก้วมัคเคลือบสีน้ำเงินใส่กาแฟ
	},
	{
		Key: "home-knifeset", CatSlug: "home-kitchen",
		NameFmt:     "%s ชุดมีดทำครัวด้ามไม้ 5 ชิ้น",
		Description: "ชุดมีดทำครัวใบสเตนเลสคมกริบ ด้ามไม้จับกระชับมือ ครบทั้งมีดเชฟ มีดหั่น และส้อมจับเนื้อ พร้อมซองหนังเก็บเป็นชุด",
		Images:      []string{unsplash("1593618998160-e34014e67546")}, // ชุดมีดครัวด้ามไม้พร้อมซองหนัง
	},
	{
		Key: "home-pot", CatSlug: "home-kitchen",
		NameFmt:     "%s หม้ออบเคลือบเซรามิกพร้อมฝา",
		Description: "หม้ออบเนื้อหนาเคลือบเซรามิก กระจายความร้อนสม่ำเสมอ เก็บความร้อนได้นาน ใช้ได้ทั้งบนเตาและในเตาอบ",
		Images:      []string{unsplash("1590794056226-79ef3a8147e1")}, // หม้ออบสีส้มพร้อมฝาบนเคาน์เตอร์ครัว
	},
	{
		Key: "home-pressure-cooker", CatSlug: "home-kitchen",
		NameFmt:     "%s หม้อความดันไฟฟ้าอเนกประสงค์",
		Description: "หม้อความดันไฟฟ้าโหมดอัตโนมัติหลายเมนู ทั้งตุ๋น นึ่ง หุงข้าว และอุ่นอาหาร หม้อในสเตนเลสถอดล้างง่าย พร้อมระบบล็อกฝานิรภัย",
		Images:      []string{unsplash("1544233726-9f1d2b27be8b")}, // หม้อความดันไฟฟ้าสเตนเลส
	},
	{
		Key: "home-kettle", CatSlug: "home-kitchen",
		NameFmt:     "%s กาต้มน้ำสแตนเลสสตีล",
		Description: "กาต้มน้ำสเตนเลสเนื้อหนา ด้ามจับกันความร้อน ปากรินเรียวควบคุมการรินได้แม่นยำ เหมาะกับการชงกาแฟดริป",
		Images:      []string{unsplash("1594213114663-d94db9b17125")}, // กาต้มน้ำสเตนเลสด้ามดำ
	},
	{
		Key: "home-oven", CatSlug: "home-kitchen",
		NameFmt:     "%s เตาอบไฟฟ้าตั้งโต๊ะ",
		Description: "เตาอบไฟฟ้าขนาดตั้งโต๊ะ ปรับอุณหภูมิและตั้งเวลาได้ ใช้อบขนม อุ่นอาหาร หรือย่างได้ในเครื่องเดียว พร้อมถาดรองอบถอดล้างง่าย",
		Images:      []string{unsplash("1574269909862-7e1d70bb8078")}, // เตาอบไฟฟ้าตั้งโต๊ะสเตนเลส
	},
	{
		Key: "home-blender", CatSlug: "home-kitchen",
		NameFmt:     "%s เครื่องปั่นอาหารความเร็วสูง",
		Description: "เครื่องปั่นมอเตอร์กำลังสูง ใบมีดสเตนเลส 6 แฉก ปั่นน้ำแข็งและผักผลไม้ได้ละเอียด โถปั่นถอดล้างง่าย ฐานยางกันลื่นมั่นคง",
		Images: []string{
			unsplash("1602928321679-560bb453f190"), // โถปั่นใส่ผักผลไม้
			unsplash("1585515320310-259814833e62"), // เครื่องปั่นพร้อมผลไม้ในโถ
		},
	},
}

// ByKey ค้นหา item จาก Key (ใช้โดย fixup tool)
func ByKey(key string) (Item, bool) {
	for _, it := range Catalog {
		if it.Key == key {
			return it, true
		}
	}
	return Item{}, false
}

// FindByProductName หา item จากชื่อสินค้าที่อยู่ใน DB โดยเช็กว่าชิ้นส่วนของ NameFmt
// (ส่วนที่ไม่ใช่ชื่อแบรนด์) ปรากฏอยู่ในชื่อครบทุกท่อนหรือไม่
//
// WHY ต้องมีคู่กับ LegacyRules? → หลัง fixup รันไปรอบหนึ่ง ชื่อสินค้าบางชิ้นถูกเปลี่ยนตามแคตตาล็อกแล้ว
// ถ้ามีแต่ LegacyRules (ซึ่งรู้จักเฉพาะชื่อเดิม) การรันรอบสองจะจับคู่ไม่ได้ → ตัวนี้ทำให้ rerun ได้เสมอ
func FindByProductName(name string) (Item, bool) {
	for _, it := range Catalog {
		matched := true
		for _, part := range strings.Split(it.NameFmt, "%s") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if !strings.Contains(name, part) {
				matched = false
				break
			}
		}
		if matched {
			return it, true
		}
	}
	return Item{}, false
}

// LegacyRule จับคู่ "ชื่อสินค้าเดิมที่อยู่ใน DB" กับ item ใหม่ในแคตตาล็อก
//
// WHY ต้องมี? ข้อมูลชุดเดิมถูก seed ไปแล้ว 100 ชิ้นและมี order/cart อ้างถึง product ID อยู่
// การ re-seed จะล้างของเดิมทิ้ง → เลือกวิธี update ทับทีละชิ้นแทน โดยใช้คีย์เวิร์ดในชื่อเดิมเป็นตัวจับคู่
//
// MenKey/WomenKey แยกกันเพราะสินค้าแฟชั่นชิ้นเดียวกันถูก seed ลงได้ทั้ง 2 หมวด
// Rename = true หมายถึงชื่อเดิมไม่มีรูปที่ตรงจริงๆ จึงต้องเปลี่ยนชื่อ+คำอธิบายตามสินค้าที่รูปเป็นอยู่
type LegacyRule struct {
	Keyword  string
	Key      string
	WomenKey string
	Rename   bool
}

// LegacyRules เรียงจาก "เจาะจงที่สุด" ไปหากว้างสุด — ต้อง match ตามลำดับนี้เท่านั้น
// (เช่น "กางเกงขาสั้นกีฬา" ต้องถูกจับก่อนกฎ "กางเกง...ยีนส์")
var LegacyRules = []LegacyRule{
	{Keyword: "กางเกงขาสั้นกีฬา", Key: "women-shorts", WomenKey: "women-shorts", Rename: true},
	{Keyword: "ยูเอสบีฮับ", Key: "acc-mouse", Rename: true},
	{Keyword: "กระทะเคลือบสารกันติด", Key: "home-pot", Rename: true},
	{Keyword: "กาต้มน้ำไฟฟ้า", Key: "home-kettle", Rename: true},
	{Keyword: "กล่องเก็บถนอมอาหาร", Key: "home-pressure-cooker", Rename: true},
	{Keyword: "มีดเชฟ", Key: "home-knifeset", Rename: true},
	{Keyword: "ชุดแก้วเซรามิก", Key: "home-mugset"},
	{Keyword: "หูฟัง", Key: "acc-headphones"},
	{Keyword: "เครื่องชาร์จเร็ว", Key: "acc-charger"},
	{Keyword: "พาวเวอร์แบงค์", Key: "acc-powerbank"},
	{Keyword: "ลำโพงบลูทูธ", Key: "acc-speaker"},
	// มือถือ/แล็ปท็อปที่ seed ไว้เดิมมีชื่อรุ่นอยู่ในชื่อสินค้าอยู่แล้ว → จับคู่กับ item ตรงรุ่นได้เลย
	// ทำให้คำอธิบายที่ update ทับพูดถึงสเปกของรุ่นนั้นจริงๆ ไม่ใช่ข้อความกลางๆ ของทั้งหมวด
	{Keyword: "โฟน X", Key: "phone-x"},
	{Keyword: "โฟน Z", Key: "phone-z"},
	{Keyword: "สมาร์ท ไลท์", Key: "phone-lite"},
	{Keyword: "พิกเซล แมกซ์", Key: "phone-max"},
	{Keyword: "โน้ต อัลตร้า", Key: "phone-note"},
	{Keyword: "โฟลด์ V", Key: "phone-fold"},
	{Keyword: "บุ๊ค โปร", Key: "laptop-book-pro"},
	{Keyword: "แอร์บุ๊ค", Key: "laptop-airbook"},
	{Keyword: "โน้ตบุ๊ค เอ็กซ์ทรีม", Key: "laptop-extreme"},
	{Keyword: "เฟล็กซ์ พีซี", Key: "laptop-flex"},
	{Keyword: "ครีเอเตอร์ โปร", Key: "laptop-creator"},
	{Keyword: "สมาร์ทโฟน", Key: "phone-x"}, // เผื่อรุ่นที่ไม่ตรงกฎด้านบน
	{Keyword: "แล็ปท็อป", Key: "laptop-book-pro"},
	// เสื้อยืด/ยีนส์ ไม่แยกชาย-หญิง เพราะชื่อเดิมระบุทรงไว้แล้ว (เช่น "ทรงสลิมฟิต")
	// ถ้าสลับไปใช้ item ของผู้หญิงซึ่งเป็นคนละทรง คำอธิบายจะขัดกับชื่อสินค้า
	{Keyword: "เสื้อยืด", Key: "men-tee"},
	{Keyword: "กางเกงยีนส์", Key: "men-jeans"},
	// ไม่ตั้ง WomenKey เพราะสินค้าเดิมชื่อ "เสื้อฮู้ด" ถ้าสลับไปใช้รูปสเวตเชิ้ตจะกลายเป็นเสื้อไม่มีฮู้ด
	// (women-sweatshirt ยังอยู่ในแคตตาล็อกสำหรับข้อมูลที่ seed ใหม่)
	{Keyword: "เสื้อฮู้ด", Key: "men-hoodie"},
	// ชื่อเดิม "เสื้อแจ็คเก็ตกันหนาว" กว้างเกินกว่าที่รูปใดรูปหนึ่งจะสื่อได้ → เปลี่ยนชื่อตามแบบที่รูปเป็น
	{Keyword: "แจ็คเก็ต", Key: "men-jacket-leather", WomenKey: "women-jacket", Rename: true},
}

// Brands คือชื่อแบรนด์สมมติที่ใช้ทั้งตอน seed และตอนแยกชื่อแบรนด์ออกจากชื่อสินค้าเดิม
var Brands = []string{"โนวา", "ซีนิท", "แอโร", "เอเปกซ์", "วอร์เท็กซ์", "ควอนตัม", "โอเมก้า", "อินฟินิตี้", "พัลส์", "ไททัน"}
