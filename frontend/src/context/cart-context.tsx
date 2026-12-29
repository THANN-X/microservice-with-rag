"use client";

import {
  createContext,
  useContext,
  useState,
  useEffect,
  useCallback,
  useRef,
  type ReactNode,
} from "react";
import type { Cart, CartItem } from "@/lib/types";
import { cartService } from "@/lib/services";
import { ApiError } from "@/lib/api";
import { useAuth } from "./auth-context";
import { useToast } from "./toast-context";

// What: payload object สำหรับ updateItem — เพิ่ม field ใหม่ได้โดยไม่ต้องแก้ signature
export interface UpdateItemPayload {
  variantId: number;
  quantity: number;
  note?: string; // reserved สำหรับอนาคต เช่น หมายเหตุสินค้า
}

// What: Guest cart item เก็บใน localStorage สำหรับผู้ใช้ที่ยังไม่ได้ login
interface GuestCartItem {
  variantId: number;
  quantity: number;
  name: string;
  price: number;
  image?: string;
  sku?: string;
  // มีค่าเฉพาะตอนกำลังย้ายเข้าบัญชี: ส่งไปกี่ชิ้น และตอนนั้นใน server มีอยู่กี่ชิ้น (ดู settleMoving)
  moving?: { userId: number; quantity: number; before: number };
}

const GUEST_CART_KEY = "guest_cart";

function loadGuestCart(): GuestCartItem[] {
  try {
    const raw = localStorage.getItem(GUEST_CART_KEY);
    return raw ? JSON.parse(raw) : [];
  } catch {
    return [];
  }
}

function saveGuestCart(items: GuestCartItem[]) {
  localStorage.setItem(GUEST_CART_KEY, JSON.stringify(items));
}

// What: แก้ guest cart ทีละชิ้น (คืน null = เอาชิ้นนั้นออก)
// Why:  อ่าน localStorage ใหม่ทุกครั้ง เพราะระหว่างรอ API อีกแท็บอาจเพิ่งใส่ของเพิ่ม
function changeGuestItem(variantId: number, change: (item: GuestCartItem) => GuestCartItem | null) {
  const items = loadGuestCart().flatMap((i) => (i.variantId === variantId ? change(i) ?? [] : i));
  if (items.length > 0) saveGuestCart(items);
  else localStorage.removeItem(GUEST_CART_KEY);
}

// หักจำนวนที่ย้ายไปแล้วออก ถ้าอีกแท็บเพิ่มจำนวนไว้ระหว่างทาง ส่วนที่เกินยังอยู่
function takeFromGuestCart(variantId: number, quantity: number) {
  changeGuestItem(variantId, (i) =>
    i.quantity > quantity ? { ...i, quantity: i.quantity - quantity, moving: undefined } : null
  );
}

// What: ชิ้นที่ส่งไปแล้วแต่ไม่รู้ผล (รีเฟรชกลางทาง หรือได้ 502) → ดูจากตะกร้าจริงว่าเข้าไปแล้วหรือยัง
// Why:  เดาว่ายังไม่เข้า = ของซ้ำ, เดาว่าเข้าแล้ว = ของหาย
function settleMoving(serverCart: Cart, userId: number) {
  for (const { variantId, moving } of loadGuestCart()) {
    if (moving?.userId !== userId) continue;
    const inServer = quantityInCart(serverCart, variantId);
    if (inServer >= moving.before + moving.quantity) takeFromGuestCart(variantId, moving.quantity);
    else changeGuestItem(variantId, (i) => ({ ...i, moving: undefined }));
  }
}

function quantityInCart(cart: Cart, variantId: number): number {
  return cart.items?.find((i) => i.variant_id === variantId)?.quantity ?? 0;
}

// What: ย้าย guest cart เข้าบัญชีทีละชิ้น ชิ้นไหนเข้าแล้วค่อยเอาออกจากเครื่อง
//       ชิ้นที่ยังไม่เข้าอยู่ใน guest cart ต่อ แล้วลองใหม่ตอน refresh ครั้งหน้า
// Returns: ตะกร้าล่าสุดจาก server + ชื่อสินค้าที่ server ไม่รับ (เอาออกแล้ว เพราะลองอีกกี่ครั้งก็ไม่ผ่าน)
async function moveGuestCart(userId: number): Promise<{ cart: Cart; rejected: string[] }> {
  let serverCart = await cartService.get();
  settleMoving(serverCart, userId);

  const guestItems = loadGuestCart();
  if (guestItems.length === 0) return { cart: serverCart, rejected: [] };

  const rejected: string[] = [];
  for (const item of guestItems) {
    const before = quantityInCart(serverCart, item.variantId);
    changeGuestItem(item.variantId, (i) => ({
      ...i,
      moving: { userId, quantity: item.quantity, before },
    }));
    try {
      // cartService.addItem จะ merge quantity ถ้า variant ซ้ำอยู่แล้ว
      serverCart = await cartService.addItem({
        variant_id: item.variantId,
        quantity: item.quantity,
        product_name: item.name,
        variant_name: item.sku,
        price: item.price,
        image_url: item.image,
      });
      takeFromGuestCart(item.variantId, item.quantity);
    } catch (e) {
      if (!(e instanceof ApiError)) break; // เน็ตหลุดหรือ session หมด → ชิ้นที่เหลือก็ไม่ผ่านเหมือนกัน
      if (e.status === 400) {
        // cart_service ตอบ 400 = ข้อมูลของชิ้นนี้ใช้ไม่ได้
        rejected.push(item.name || `สินค้า #${item.variantId}`);
        changeGuestItem(item.variantId, () => null);
      }
    }
  }

  serverCart = await cartService.get();
  settleMoving(serverCart, userId);
  return { cart: serverCart, rejected };
}

// What: ให้ย้าย guest cart ได้ทีละแท็บ
// Why:  localStorage ใช้ร่วมกันทุกแท็บ สองแท็บย้ายพร้อมกัน = ของเข้าตะกร้าสองเท่า
//       navigator.locks มีเฉพาะ https กับ localhost ถ้าไม่มีก็ย้ายโดยไม่ล็อก
function withGuestCartLock<T>(task: () => Promise<T>): Promise<T> {
  if (!navigator.locks) return task();
  return navigator.locks.request(GUEST_CART_KEY, task) as Promise<T>;
}

// What: คำขอที่แตะตะกร้าฝั่ง server ทำทีละอันตามลำดับที่สั่ง
// Why:  ทุกคำตอบคือตะกร้าทั้งใบ ถ้ายิงพร้อมกันแล้วคำตอบเก่ามาถึงทีหลัง จอจะค้างที่เลขเก่า
let cartQueue: Promise<unknown> = Promise.resolve();
function enqueue<T>(task: () => Promise<T>): Promise<T> {
  const run = cartQueue.then(task);
  cartQueue = run.catch(() => {}); // อันนี้พังก็ไม่ขวางอันถัดไป
  return run;
}

// แปลง GuestCartItem[] เป็น Cart shape เพื่อให้ UI ใช้ร่วมกันได้
function guestItemsToCart(items: GuestCartItem[]): Cart {
  return {
    cart_id: 0,
    user_id: 0,
    items: items.map((g) => ({
      variant_id: g.variantId,
      quantity: g.quantity,
      price: g.price,
      product_name: g.name,
      variant_name: g.sku ?? "",
      image_url: g.image ?? "",
    } as CartItem)),
    created_at: "",
    updated_at: "",
  };
}

interface CartState {
  cart: Cart | null;
  itemCount: number;
  loading: boolean;
  addingItem: boolean; // #1 loading state สำหรับ addItem
  isGuest: boolean;    // #2 true เมื่อยังไม่ login หรือเป็น admin (ไม่มีตะกร้าฝั่ง server ทั้งคู่)
  // What: Set ของ variantId ที่กำลัง pending อยู่ — ใช้แสดง spinner ระดับ item
  updatingItems: Set<number>;
  refresh: () => Promise<void>;
  addItem: (variantId: number, quantity: number, meta?: { name: string; price: number; image?: string; sku?: string }) => Promise<boolean>; // false = เพิ่มไม่สำเร็จ (ขึ้น toast ให้แล้ว)
  updateItem: (payload: UpdateItemPayload) => void;
  updatePrices: (prices: Map<number, number>) => void; // variantId → ราคาใหม่
  removeItem: (variantId: number) => Promise<void>;
  clearCart: () => Promise<void>;
}

const CartContext = createContext<CartState | undefined>(undefined);

export function CartProvider({ children }: { children: ReactNode }) {
  const { user: account } = useAuth();
  // Why: admin ไม่มีตะกร้าฝั่ง server (BFF ตอบ 403) → ให้ใช้ guest cart เหมือนคนที่ยังไม่ login
  //      ถ้าถือว่า admin เป็น user ด้วย ของใน guest cart จะถูกโอนออกแล้วหายไปตอน login admin
  const user = account?.role === "customer" ? account : null;
  const toast = useToast();
  const [cart, setCart] = useState<Cart | null>(null);
  const [loading, setLoading] = useState(false);
  const [addingItem, setAddingItem] = useState(false); // #1
  // What: ใช้ Set เพราะ lookup O(1) และ immutable spread ทำให้ React re-render ถูกต้อง
  const [updatingItems, setUpdatingItems] = useState<Set<number>>(new Set());

  const isGuest = !user; // #2

  const setItemUpdating = (variantId: number, isUpdating: boolean) => {
    setUpdatingItems((prev) => {
      const next = new Set(prev);
      isUpdating ? next.add(variantId) : next.delete(variantId);
      return next;
    });
  };

  // What: เก็บ debounce timer แยกต่อ variantId เพื่อไม่ให้การกดสินค้าชิ้นหนึ่ง
  //       ยกเลิก timer ของสินค้าอีกชิ้น
  const debounceTimers = useRef<Map<number, ReturnType<typeof setTimeout>>>(new Map());

  // What: จำนวนที่กดไว้แต่ server ยังไม่ยืนยัน (variantId → จำนวน) ดู applyServerCart
  const pendingQty = useRef<Map<number, number>>(new Map());

  // เลิกสนใจจำนวนที่กดไว้ ทั้งที่ยังรอส่งและที่วางทับบนจอ
  const dropPendingQty = (variantId: number) => {
    clearTimeout(debounceTimers.current.get(variantId));
    debounceTimers.current.delete(variantId);
    pendingQty.current.delete(variantId);
  };

  // #3 Cleanup: ล้างของค้างทั้งหมดเมื่อ unmount หรือเปลี่ยนคน login
  const userId = user?.id ?? null;
  const activeUserId = useRef<number | null>(null);
  useEffect(() => {
    const timers = debounceTimers.current;
    const pending = pendingQty.current;
    activeUserId.current = userId;
    return () => {
      timers.forEach((t) => clearTimeout(t));
      timers.clear();
      pending.clear();
    };
  }, [userId]);

  // What: เอาตะกร้าจาก server ขึ้นจอ โดยคงจำนวนที่ลูกค้ากดไว้แต่ยังไม่ได้บันทึก
  // Why:  คำตอบของสินค้า A พกเลขเก่าของสินค้า B มาด้วย ถ้าวางทับตรงๆ B จะเด้งกลับ
  //       แล้วการกด + ครั้งต่อไปจะนับจากเลขเก่า
  const applyServerCart = useCallback((c: Cart) => {
    if (c.user_id !== activeUserId.current) return; // logout ไปแล้วระหว่างรอคำตอบ
    setCart({
      ...c,
      items: (c.items ?? []).map((i) => ({
        ...i,
        quantity: pendingQty.current.get(i.variant_id) ?? i.quantity,
      })),
    });
  }, []);

  // #6 Cross-tab sync: ฟัง storage event จาก tab อื่น
  // Why: storage event ไม่ fire ใน tab ที่เขียนเอง — จึงใช้ sync ข้าม tab ได้พอดี
  useEffect(() => {
    if (!isGuest) return;
    const handleStorage = (e: StorageEvent) => {
      if (e.key !== GUEST_CART_KEY) return;
      try {
        const items: GuestCartItem[] = e.newValue ? JSON.parse(e.newValue) : [];
        setCart(items.length > 0 ? guestItemsToCart(items) : null);
      } catch {
        // JSON parse fail — ปล่อยผ่าน
      }
    };
    window.addEventListener("storage", handleStorage);
    return () => window.removeEventListener("storage", handleStorage);
  }, [isGuest]);

  const refresh = useCallback(async () => {
    if (!user) {
      // #2 โหลด guest cart จาก localStorage แทน
      const items = loadGuestCart();
      setCart(items.length > 0 ? guestItemsToCart(items) : null);
      return;
    }

    // #5 Merge: ถ้า login แล้วมีของใน guest cart ให้โอนเข้า server cart ก่อน
    setLoading(true);
    let rejected: string[] = [];
    try {
      const moved = await enqueue(() => withGuestCartLock(() => moveGuestCart(user.id)));
      rejected = moved.rejected;
      applyServerCart(moved.cart);
    } catch {
      if (activeUserId.current === user.id) setCart(null);
    } finally {
      setLoading(false);
    }

    if (activeUserId.current !== user.id) return;
    if (rejected.length > 0) {
      toast(`ย้ายเข้าตะกร้าไม่ได้: ${rejected.join(", ")} กรุณาเลือกสินค้าใหม่`, "error");
    }
    const left = loadGuestCart().length;
    if (left > 0) {
      toast(`ยังย้ายสินค้าเข้าตะกร้าไม่ครบ ค้างอยู่ ${left} รายการ รีเฟรชหน้านี้เพื่อลองใหม่`, "error");
    }
  }, [user, applyServerCart, toast]);

  useEffect(() => {
    refresh();
  }, [refresh]);

  // #1 addItem: loading state + error handling + guest support
  const addItem = async (
    variantId: number,
    quantity: number,
    meta?: { name: string; price: number; image?: string; sku?: string }
  ) => {
    if (isGuest) {
      // #2 Guest cart — เก็บลง localStorage
      const items = loadGuestCart();
      const existing = items.find((i) => i.variantId === variantId);
      if (existing) {
        existing.quantity += quantity;
      } else {
        items.push({
          variantId,
          quantity,
          name: meta?.name ?? "",
          price: meta?.price ?? 0,
          image: meta?.image,
          sku: meta?.sku,
        });
      }
      saveGuestCart(items);
      setCart(guestItemsToCart(items));
      toast("เพิ่มสินค้าลงตะกร้าแล้ว", "success");
      return true;
    }

    // จำนวนของชิ้นนี้ที่กดไว้ยังไม่ได้ส่ง → ส่งก่อน ไม่งั้นมันจะไปทับจำนวนที่กำลังจะเพิ่ม
    if (debounceTimers.current.has(variantId)) saveQuantity(variantId);

    setAddingItem(true);
    try {
      const c = await enqueue(() =>
        cartService.addItem({
          variant_id: variantId,
          quantity,
          product_name: meta?.name,
          variant_name: meta?.sku,
          price: meta?.price,
          image_url: meta?.image,
        })
      );
      applyServerCart(c);
      toast("เพิ่มสินค้าลงตะกร้าแล้ว", "success");
      return true;
    } catch {
      toast("ไม่สามารถเพิ่มสินค้าได้ กรุณาลองใหม่อีกครั้ง", "error");
      return false;
    } finally {
      setAddingItem(false);
    }
  };

  // What: ส่งจำนวนที่กดไว้ของสินค้าชิ้นนี้ขึ้น server
  const saveQuantity = async (variantId: number) => {
    clearTimeout(debounceTimers.current.get(variantId));
    debounceTimers.current.delete(variantId); // #4
    const quantity = pendingQty.current.get(variantId);
    if (quantity === undefined) return;

    // ได้ผลแล้ว → กลับไปเชื่อเลขของ server เว้นแต่ลูกค้ากดเลขใหม่ไว้อีกระหว่างรอ
    const settle = () => {
      if (pendingQty.current.get(variantId) === quantity) pendingQty.current.delete(variantId);
    };

    setItemUpdating(variantId, true);
    try {
      const c = await enqueue(() => cartService.updateItem(variantId, { quantity }));
      settle();
      applyServerCart(c);
    } catch {
      settle();
      // What: ถ้า API fail ให้ sync กลับมาจาก server เพื่อแก้ค่าที่ optimistic ไว้
      await refresh();
      // #4 แจ้ง user ว่าทำไมตัวเลขถึงเด้งกลับ
      toast("อัปเดตจำนวนสินค้าไม่สำเร็จ กรุณาลองใหม่", "error");
    } finally {
      setItemUpdating(variantId, false);
    }
  };

  const updateItem = ({ variantId, quantity }: UpdateItemPayload) => {
    if (isGuest) {
      // #2 Guest cart update
      const items = loadGuestCart().map((i) =>
        i.variantId === variantId ? { ...i, quantity } : i
      );
      saveGuestCart(items);
      setCart(guestItemsToCart(items));
      return;
    }

    pendingQty.current.set(variantId, quantity);
    // What: Optimistic UI — อัปเดต state ทันทีให้ผู้ใช้เห็นก่อน ไม่ต้องรอ API
    setCart((prev) => {
      if (!prev) return prev;
      return {
        ...prev,
        items: prev.items.map((item) =>
          item.variant_id === variantId ? { ...item, quantity } : item
        ),
      };
    });

    // What: Debounce — ยกเลิก timer เก่าของ variantId นี้ก่อน แล้วตั้งอันใหม่
    // Why:  ถ้ากด + หลายครั้งติดกันจะยิง API แค่ครั้งเดียวหลังหยุดกด 400ms
    clearTimeout(debounceTimers.current.get(variantId));
    debounceTimers.current.set(variantId, setTimeout(() => saveQuantity(variantId), 400));
  };

  // What: เปลี่ยนราคาในตะกร้าเป็นราคาปัจจุบัน หลังร้านปรับราคา
  // Why ไม่สนว่าบันทึกสำเร็จไหม: ถ้าไม่สำเร็จ ครั้งหน้าจอโชว์ราคาเก่า แล้ว order_service จะเตือนลูกค้าอีกรอบ
  // Why ไม่มีทางของ guest: เรียกจากหน้า checkout ซึ่งต้อง login ก่อน
  const updatePrices = (prices: Map<number, number>) => {
    setCart((prev) =>
      prev && {
        ...prev,
        items: prev.items.map((i) => ({ ...i, price: prices.get(i.variant_id) ?? i.price })),
      }
    );
    prices.forEach((price, variantId) => {
      enqueue(() => cartService.updateItemPrice(variantId, price)).catch(() => {});
    });
  };

  const removeItem = async (variantId: number) => {
    if (isGuest) {
      // #2 Guest cart remove
      const items = loadGuestCart().filter((i) => i.variantId !== variantId);
      saveGuestCart(items);
      setCart(items.length > 0 ? guestItemsToCart(items) : null);
      return;
    }

    dropPendingQty(variantId); // กด + แล้วลบทันที → ไม่ต้องส่งจำนวนของชิ้นที่ไม่มีแล้ว
    setItemUpdating(variantId, true);
    try {
      applyServerCart(await enqueue(() => cartService.removeItem(variantId)));
    } catch {
      await refresh();
      toast("ลบสินค้าไม่สำเร็จ กรุณาลองใหม่", "error");
    } finally {
      setItemUpdating(variantId, false);
    }
  };

  const clearCart = async () => {
    if (isGuest) {
      localStorage.removeItem(GUEST_CART_KEY);
      setCart(null);
      return;
    }
    [...pendingQty.current.keys()].forEach(dropPendingQty);
    // ลองซ้ำหนึ่งครั้งถ้าพังเร็ว และทำในคิวเดียวกัน ของที่หยิบใส่หลังจากนี้ในแท็บนี้จึงไม่โดนลบไปด้วย
    // ถ้าค้างนานแล้วค่อยพัง ห้ามลองซ้ำ เพราะระหว่างนั้นลูกค้าอาจหยิบของใหม่จากอีกแท็บ
    await enqueue(async () => {
      const startedAt = Date.now();
      try {
        await cartService.clear();
      } catch (e) {
        if (Date.now() - startedAt > 3000) throw e;
        await new Promise((r) => setTimeout(r, 1000));
        await cartService.clear();
      }
    });
    setCart(null);
  };

  const itemCount = cart?.items?.reduce((n, i) => n + i.quantity, 0) ?? 0;

  return (
    <CartContext.Provider
      value={{ cart, itemCount, loading, addingItem, isGuest, updatingItems, refresh, addItem, updateItem, updatePrices, removeItem, clearCart }}
    >
      {children}
    </CartContext.Provider>
  );
}

export function useCart() {
  const ctx = useContext(CartContext);
  if (!ctx) throw new Error("useCart must be inside CartProvider");
  return ctx;
}
