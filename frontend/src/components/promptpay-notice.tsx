// pk_test_ = Stripe โหมดทดสอบ → ไม่มีเงินจริง และ QR พาไปหน้าจ่ายทดสอบของ Stripe ไม่ใช่รหัสพร้อมเพย์
// WHY ดูจาก key? ถ้าวันหนึ่งเปลี่ยนเป็น key จริง ข้อความ "ไม่ตัดเงินจริง" ต้องหายไปเอง ไม่ต้องมีใครจำมาลบ
export const isStripeTestMode = (process.env.NEXT_PUBLIC_STRIPE_PUBLISHABLE_KEY || "").startsWith("pk_test_");

/** บอกลูกค้าว่า PromptPay ในเว็บนี้ทำอะไรได้และยังทำอะไรไม่ได้ ใช้ทุกที่ที่เลือกหรือแสดง QR */
export function PromptPayNotice({ className = "" }: { className?: string }) {
  return (
    <div
      role="note"
      className={`bg-secondary-container text-on-secondary-container rounded-xl px-5 py-4 text-xs leading-relaxed text-left ${className}`}
    >
      {isStripeTestMode && (
        <>
          <p className="font-bold text-sm mb-1.5">พร้อมเพย์ในเว็บนี้เป็นโหมดทดสอบ</p>
          <ul className="list-disc pl-4 space-y-1">
            <li>ไม่มีการตัดเงินจริง และใช้แอปธนาคารจ่ายไม่ได้</li>
            <li>อยากลองจ่าย ให้ใช้กล้องมือถือสแกน QR แล้วกดยืนยันในหน้าทดสอบของ Stripe</li>
          </ul>
        </>
      )}
      {/* การคืนเงิน PromptPay ต้องให้ลูกค้าแจ้งเลขบัญชีกับ Stripe ก่อน ซึ่งระบบยังไม่รองรับ */}
      <p className={isStripeTestMode ? "mt-2" : ""}>
        <strong>ยังคืนเงินทางพร้อมเพย์ไม่ได้</strong> ถ้าคำสั่งซื้อถูกยกเลิกหลังจ่ายแล้ว ระบบจะยังไม่ส่งเงินกลับไปให้
        {isStripeTestMode ? " อยากลองให้ครบทั้งจ่ายและคืนเงิน ให้เลือกบัตรตอนสั่งซื้อ" : " ถ้าอาจต้องยกเลิก กรุณาเลือกบัตรตอนสั่งซื้อ"}
      </p>
    </div>
  );
}
